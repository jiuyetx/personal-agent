"""Run the production sender against local fakes. No network or credentials."""
import hashlib
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import edge


SENDER = Path(__file__).resolve().parents[2] / "deploy/send-release.sh"
REPO = Path(__file__).resolve().parents[2]
AGENT_SHA = hashlib.sha256(b"agent").hexdigest()
WEBCHAT_SHA = hashlib.sha256(b"webchat").hexdigest()


def sql_ops():
    ops = []
    for f in sorted((REPO / "migrations").glob("*.sql")):
        ops.append(f"sql {f.name} {hashlib.sha256(f.read_bytes()).hexdigest()}")
    base = REPO / "deploy" / "sql-baseline.txt"
    ops.append("sql-baseline " + hashlib.sha256(base.read_bytes()).hexdigest())
    ops.append("sql-apply")
    return ops


class OracleFlow(unittest.TestCase):
    def simulate(self, expected, success=True, **overrides):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ("agent", "webchat"):
                (root / name).write_text(name)
            for command, program in {
                "gh": 'echo "${LATEST:-$GITHUB_SHA}"',
                "ssh": """
                    read -r operation rest
                    cat > /dev/null
                    if [ -n "$rest" ]; then echo "$operation $rest" >> sent; else echo "$operation" >> sent; fi
                    test "$operation" != "$FAIL_AT" || exit 1
                    test -z "${SSH_KEY:-}${HOST_KEY:-}${GH_TOKEN:-}" || exit 1
                    if [ -n "$rest" ]; then echo "$operation $rest OK"; else echo "$operation OK"; fi
                """,
            }.items():
                script = root / command
                script.write_text("#!/bin/bash\nset -e\n" + program)
                script.chmod(0o700)
            env = dict(PATH=tmp + ":" + os.environ["PATH"], TMPDIR=tmp,
                       GITHUB_ACTIONS="true", GITHUB_EVENT_NAME="push", GITHUB_REF="refs/heads/main",
                       GITHUB_SHA="current", GITHUB_REPOSITORY="example/test", GH_TOKEN="fixture",
                       SSH_HOST="127.0.0.1", SSH_KEY="fixture", HOST_KEY="ssh-ed25519 fixture",
                       TARGET="all", MODE="deploy")
            result = subprocess.run(["bash", str(SENDER)], cwd=root, env=env | overrides,
                                    capture_output=True, text=True, timeout=10)
            log = root / "sent"
            self.assertEqual(log.read_text().splitlines() if log.exists() else [], expected)
            self.assertEqual(result.returncode == 0, success, result.stderr)
            self.assertFalse(any(p.is_dir() for p in root.iterdir()))

    def test_main_checks_both_receivers_before_any_restart(self):
        sql = sql_ops()
        deploy = [f"verify {AGENT_SHA}", f"verify-webchat {WEBCHAT_SHA}"] + sql + \
                 [f"deploy-webchat {WEBCHAT_SHA}", f"deploy {AGENT_SHA}"]
        self.simulate(deploy)
        self.simulate(deploy[:2], False, FAIL_AT="verify-webchat")
        self.simulate(deploy[:2 + len(sql) + 1], False, FAIL_AT="deploy-webchat")
        self.simulate(deploy[:2 + len(sql)], False, FAIL_AT="sql-apply")

    def test_no_transfer_outside_release_context(self):
        for context in (dict(GITHUB_EVENT_NAME="pull_request"), dict(GITHUB_REF="refs/heads/topic"),
                        dict(LATEST="superseded"), dict(SSH_KEY=""), dict(TARGET="edge"),
                        dict(GITHUB_ACTIONS="false")):
            with self.subTest(context=context):
                self.simulate([], False, **context)

    def test_manual_target_only(self):
        sql = sql_ops()
        sha = {"agent": AGENT_SHA, "webchat": WEBCHAT_SHA}
        for mode in ("verify", "deploy"):
            for target, suffix in (("agent", ""), ("webchat", "-webchat")):
                expected = sql + [f"{mode}{suffix} {sha[target]}"] \
                    if target == "agent" and mode == "deploy" \
                    else [f"{mode}{suffix} {sha[target]}"]
                self.simulate(expected, GITHUB_EVENT_NAME="workflow_dispatch",
                              TARGET=target, MODE=mode)


class WorkerFlow(unittest.TestCase):
    def test_only_trusted_main_with_all_settings_can_publish(self):
        settings = dict(GITHUB_ACTIONS="true", GITHUB_EVENT_NAME="push", GITHUB_REF="refs/heads/main",
                        WORKER_NAME="test-worker", WEBCHAT_HOST="chat.example.test",
                        WEBCHAT_ZONE="example.test", CLOUDFLARE_ACCOUNT_ID="fixture",
                        CLOUDFLARE_API_TOKEN="fixture")
        with patch.object(edge.subprocess, "run") as run, patch("builtins.print"):
            run.return_value.returncode = 0
            for override in (dict(GITHUB_EVENT_NAME="pull_request"), dict(GITHUB_REF="refs/heads/topic"),
                             dict(CLOUDFLARE_API_TOKEN=""), dict(GITHUB_ACTIONS="false")):
                with patch.dict(os.environ, settings | override, clear=True), self.assertRaises(SystemExit):
                    edge.main("deploy")
            run.assert_not_called()
            for event in ("push", "workflow_dispatch"):
                with patch.dict(os.environ, settings | dict(GITHUB_EVENT_NAME=event), clear=True):
                    edge.main("deploy")
                self.assertNotIn("--dry-run", run.call_args.args[0])
            self.assertEqual(run.call_count, 2)
            with patch.dict(os.environ, {}, clear=True):
                edge.main("verify")
            self.assertIn("--dry-run", run.call_args.args[0])
