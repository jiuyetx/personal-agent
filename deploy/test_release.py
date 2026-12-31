"""Use fake systemd responses and a disposable executable. Never call sudo."""
import hashlib
from importlib.machinery import SourceFileLoader
from importlib.util import module_from_spec, spec_from_loader
import io
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch, Mock

loader = SourceFileLoader("receiver", str(Path(__file__).with_name("pa-release")))
receiver = module_from_spec(spec_from_loader(loader.name, loader))
loader.exec_module(receiver)
ELF = b"\x7fELF\x02\x01\x01" + bytes(9) + b"\x02\x00\xb7\x00" + bytes(44)


def packet(mode, data=ELF):
    return io.BytesIO(mode + b" " + hashlib.sha256(data).hexdigest().encode() + b"\n" + data)


class ReleaseTest(unittest.TestCase):
    def test_reject_bad_input(self):
        for stream in (packet(b"shell"), packet(b"deploy-other"), packet(b"deploy", bytes(64)),
                       io.BytesIO(packet(b"deploy").getvalue()[:-1])):
            with tempfile.TemporaryFile() as out, self.assertRaises(ValueError):
                receiver.receive(stream, out)

    def simulate(self, mode, failed=False, migrate_fails=False):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            web = mode.endswith(b"-webchat")
            agent = root / ("webchat" if web else "agent")
            backup = agent.with_suffix(".previous")
            identity = ["pa_webchat", "simple", ""] if web else ["personal-agent", "notify", ""]
            agent.write_bytes(b"old")
            restart = Mock(side_effect=[RuntimeError(), None] if failed else [None])
            migrate = Mock(side_effect=[RuntimeError(), None] if migrate_fails else None)
            with (patch.multiple(receiver, ROOT=root, EXE=root / "agent", BACKUP=root / "agent.previous",
                                 WEBCHAT=root / "webchat", restart_webchat=restart if web else Mock(),
                                 restart=Mock() if web else restart, migrate_webchat=migrate,
                                 compatible_webchat=Mock(return_value=True), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 systemctl=Mock(side_effect=identity + [""] * 4)),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(mode))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                if failed or migrate_fails:
                    with self.assertRaisesRegex(RuntimeError, "restored"):
                        receiver.release()
                    self.assertEqual(restart.call_count, 2 if failed else 1)
                    self.assertEqual(agent.read_bytes(), b"old")
                else:
                    receiver.release()
                    if mode.startswith(b"verify"):
                        restart.assert_not_called()
                        migrate.assert_not_called()
                        self.assertEqual(agent.read_bytes(), b"old")
                        self.assertFalse(backup.exists())
                    else:
                        restart.assert_called_once()
                        self.assertEqual(agent.read_bytes(), ELF)
                        self.assertEqual(backup.read_bytes(), b"old")
                        if web and mode == b"deploy-webchat":
                            migrate.assert_called_once()
                        else:
                            migrate.assert_not_called()

    def test_chat(self):
        self.simulate(b"verify-webchat")
        self.simulate(b"deploy-webchat")
        self.simulate(b"deploy-webchat", True)
        self.simulate(b"deploy-webchat", migrate_fails=True)

    def test_incompatible_candidate_leaves_running_service_unchanged(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            agent = root / "webchat"
            agent.write_bytes(b"old")
            ctl = Mock(side_effect=["pa_webchat", "simple", ""])
            restart, migrate = Mock(), Mock()
            with (patch.multiple(receiver, ROOT=root, WEBCHAT=agent, systemctl=ctl,
                                 compatible_webchat=Mock(return_value=False), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 migrate_webchat=migrate, restart_webchat=restart),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(b"deploy-webchat"))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                with self.assertRaisesRegex(RuntimeError, "incompatible webchat candidate"):
                    receiver.release()
            self.assertEqual(agent.read_bytes(), b"old")
            self.assertEqual(ctl.call_count, 3)
            restart.assert_not_called()
            migrate.assert_not_called()

    def test_failed_migration_does_not_restart_incompatible_previous(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            agent = root / "webchat"
            agent.write_bytes(b"old")
            restart, migrate = Mock(), Mock(side_effect=RuntimeError("migration failure"))
            ctl = Mock(side_effect=["pa_webchat", "simple", "", "", ""])
            with (patch.multiple(receiver, ROOT=root, WEBCHAT=agent, systemctl=ctl,
                                 compatible_webchat=Mock(side_effect=[True, False]), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 migrate_webchat=migrate, restart_webchat=restart),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(b"deploy-webchat"))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                with self.assertRaisesRegex(RuntimeError, "incompatible; service stopped"):
                    receiver.release()
            self.assertEqual(agent.read_bytes(), ELF)
            self.assertEqual(agent.with_suffix(".previous").read_bytes(), b"old")
            restart.assert_not_called()
            migrate.assert_called_once()

    def test_failed_recovery_migration_leaves_webchat_stopped(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            agent = root / "webchat"
            agent.write_bytes(b"old")
            restart = Mock()
            migrate = Mock(side_effect=[RuntimeError("candidate"), RuntimeError("recovery")])
            ctl = Mock(side_effect=["pa_webchat", "simple", "", "", ""])
            with (patch.multiple(receiver, ROOT=root, WEBCHAT=agent, systemctl=ctl,
                                 compatible_webchat=Mock(return_value=True), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 migrate_webchat=migrate, restart_webchat=restart),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(b"deploy-webchat"))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                with self.assertRaisesRegex(RuntimeError, "recovery"):
                    receiver.release()
            self.assertEqual(agent.read_bytes(), b"old")
            self.assertEqual(migrate.call_count, 2)
            restart.assert_not_called()

    def test_backup_failure_restarts_unchanged_webchat(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            agent = root / "webchat"
            agent.write_bytes(b"old")
            restart, migrate = Mock(), Mock()
            ctl = Mock(side_effect=["pa_webchat", "simple", "", ""])
            with (patch.multiple(receiver, ROOT=root, WEBCHAT=agent, systemctl=ctl,
                                 compatible_webchat=Mock(return_value=True), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 migrate_webchat=migrate, restart_webchat=restart),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(b"deploy-webchat"))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                ops.link = Mock(side_effect=OSError("link failed"))
                with self.assertRaisesRegex(RuntimeError, "backup failed"):
                    receiver.release()
            self.assertEqual(agent.read_bytes(), b"old")
            restart.assert_called_once()
            migrate.assert_not_called()

    def test_failed_health_and_stop_never_swaps_old_under_running_candidate(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            agent = root / "webchat"
            agent.write_bytes(b"old")
            restart, migrate = Mock(side_effect=RuntimeError("health")), Mock()
            ctl = Mock(side_effect=["pa_webchat", "simple", "", "", RuntimeError("stop failed")])
            with (patch.multiple(receiver, ROOT=root, WEBCHAT=agent, systemctl=ctl,
                                 compatible_webchat=Mock(return_value=True), webchat_target=Mock(return_value=("pa_webchat", "5432")),
                                 migrate_webchat=migrate, restart_webchat=restart),
                  patch.object(receiver.sys, "stdin", Mock(buffer=packet(b"deploy-webchat"))),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                with self.assertRaisesRegex(RuntimeError, "stop failed"):
                    receiver.release()
            self.assertEqual(agent.read_bytes(), ELF)
            self.assertEqual(agent.with_suffix(".previous").read_bytes(), b"old")
            migrate.assert_called_once()

    def test_chat_health(self):
        with patch.object(receiver, "systemctl", side_effect=["", "same", "", "same"]), \
             patch.object(receiver.time, "sleep"), patch.object(receiver.http.client, "HTTPConnection") as http:
            http.return_value.getresponse.return_value.status = 401
            receiver.restart_webchat()
            http.return_value.request.assert_called_once_with("GET", "/v1/session")
            http.return_value.close.assert_called_once()

    def test_isolated_cluster_port(self):
        for dsn, port in (
            ("dbname=pa_webchat", "5432"),
            ("host=/var/run/postgresql port=55432 dbname=pa_webchat", "55432"),
            ("postgresql://localhost:55432/pa_webchat", "55432"),
            ("postgres:///pa_webchat?port=55432", "55432"),
        ):
            with self.subTest(dsn=dsn):
                self.assertEqual(receiver.migration_target(dsn), ("pa_webchat", port))
        for dsn in ("dbname=postgres", "dbname=pa_webchat port=0", "dbname=pa_webchat port=65536",
                    "postgres:///pa_webchat?port=other", "dbname=pa_webchat-test"):
            with self.assertRaises(ValueError):
                receiver.migration_target(dsn)

    def test_webchat_target_requires_one_effective_assignment(self):
        with tempfile.TemporaryDirectory() as d:
            envfile = Path(d) / "webchat.env"
            envfile.write_text('# WEBCHAT_DATABASE_URL=dbname=pa_webchat_commented\n'
                               'WEBCHAT_DATABASE_URL=dbname=pa_webchat_first\n'
                               'WEBCHAT_DATABASE_URL=dbname=pa_webchat_stale\n')
            with patch.object(receiver, "systemctl", Mock(side_effect=["", str(envfile)])):
                with self.assertRaisesRegex(RuntimeError, "ambiguous webchat database target"):
                    receiver.webchat_target()
            envfile.write_text('WEBCHAT_DATABASE_URL="dbname=pa_webchat_test port=55432"\n')
            with patch.object(receiver, "systemctl", Mock(side_effect=["", str(envfile)])):
                self.assertEqual(receiver.webchat_target(), ("pa_webchat_test", "55432"))
            with patch.object(receiver, "systemctl", Mock(side_effect=['WEBCHAT_DATABASE_URL=dbname=pa_webchat_env', str(envfile)])):
                with self.assertRaisesRegex(RuntimeError, "ambiguous webchat database target"):
                    receiver.webchat_target()

    def test_webchat_target_systemd_environment_files(self):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            api = root / "api.env"
            api.write_text('WEBCHAT_DATABASE_URL="dbname=pa_webchat_test port=55432"\n')
            other = root / "other.env"
            other.write_text('OTHER_SETTING=1\n')
            second = root / "second.env"
            second.write_text('WEBCHAT_DATABASE_URL=dbname=pa_webchat_stale\n')
            missing = root / "missing.env"
            for files in (
                f"{api} (ignore_errors=no)\n{other} (ignore_errors=yes)",
                f"{api} (ignore_errors=no) {other} (ignore_errors=yes)",
                f"-{missing} (ignore_errors=yes)\n{api} (ignore_errors=no)",
            ):
                with self.subTest(files=files), patch.object(receiver, "systemctl", Mock(side_effect=["", files])):
                    self.assertEqual(receiver.webchat_target(), ("pa_webchat_test", "55432"))
            files = f"{api} (ignore_errors=no)\n{second} (ignore_errors=yes)"
            with patch.object(receiver, "systemctl", Mock(side_effect=["", files])):
                with self.assertRaisesRegex(RuntimeError, "ambiguous webchat database target"):
                    receiver.webchat_target()

    def test_migrate_forwards_only_database_and_port(self):
        env = 'WEBCHAT_DATABASE_URL="host=/var/run/postgresql port=55432 user=pa_webchat dbname=pa_webchat"'
        with patch.object(receiver, "systemctl", side_effect=[env, ""]), \
             patch.object(receiver.subprocess, "run", return_value=Mock(returncode=0)) as run:
            receiver.migrate_webchat()
        self.assertEqual(run.call_args.args[0], ["runuser", "-u", "postgres", "--",
                         str(receiver.WEBCHAT), "migrate", "--db", "pa_webchat", "--port", "55432"])

    def test_verify(self):
        self.simulate(b"verify")

    def test_deploy(self):
        self.simulate(b"deploy")

    def test_rollback(self):
        self.simulate(b"deploy", True)


if __name__ == "__main__":
    unittest.main()
