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
            migrate = Mock(side_effect=RuntimeError() if migrate_fails else None)
            with (patch.multiple(receiver, ROOT=root, EXE=root / "agent", BACKUP=root / "agent.previous",
                                 WEBCHAT=root / "webchat", restart_webchat=restart if web else Mock(),
                                 restart=Mock() if web else restart, migrate_webchat=migrate,
                                 systemctl=Mock(side_effect=identity)),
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
