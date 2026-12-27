"""Run the production sender against local fakes. No network or credentials."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import edge


SENDER = Path(__file__).resolve().parents[2] / "deploy/send-release.sh"


class OracleFlow(unittest.TestCase):
    def simulate(self, expected, success=True, **overrides):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for name in ("agent", "webchat"):
                (root / name).write_text(name)
            for command, program in {
                "gh": 'echo "${LATEST:-$GITHUB_SHA}"',
                "ssh": """
                    read -r operation digest
                    binary=$(cat)
                    echo "$operation $binary" >> sent
                    test "$operation" != "$FAIL_AT" || exit 1
                    test -z "${SSH_KEY:-}${HOST_KEY:-}${GH_TOKEN:-}" || exit 1
                    echo "$operation $digest OK"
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
        self.simulate(["verify agent", "verify-webchat webchat", "deploy-webchat webchat", "deploy agent"])
        self.simulate(["verify agent", "verify-webchat webchat"], False, FAIL_AT="verify-webchat")
        self.simulate(["verify agent", "verify-webchat webchat", "deploy-webchat webchat"],
                      False, FAIL_AT="deploy-webchat")

    def test_no_transfer_outside_release_context(self):
        for context in (dict(GITHUB_EVENT_NAME="pull_request"), dict(GITHUB_REF="refs/heads/topic"),
                        dict(LATEST="superseded"), dict(SSH_KEY=""), dict(TARGET="edge"),
                        dict(GITHUB_ACTIONS="false")):
            with self.subTest(context=context):
                self.simulate([], False, **context)

    def test_manual_target_only(self):
        for mode in ("verify", "deploy"):
            for target, suffix in (("agent", ""), ("webchat", "-webchat")):
                self.simulate([f"{mode}{suffix} {target}"], GITHUB_EVENT_NAME="workflow_dispatch",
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
