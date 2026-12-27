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
            header = stream.readline(256)
            with tempfile.TemporaryFile() as out, self.assertRaises(ValueError):
                receiver.receive(stream, out, header)

    def simulate_sql(self, header, payload, files=None, applied=()):
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            mig = root / "migrations"
            mig.mkdir()
            for name, content in (files or {}).items():
                (mig / name).write_text(content)
            stream = io.BytesIO(header + payload)
            psql = Mock(return_value=Mock(returncode=0, stdout=""))
            with (patch.multiple(receiver, ROOT=root, MIGRATIONS=mig,
                                 AGENT_DB_CONFIG=root / "postgres.json",
                                 agent_db=Mock(return_value="personal_agent"),
                                 psql=psql, applied_names=Mock(return_value=set(applied))),
                  patch.object(receiver.sys, "stdin", Mock(buffer=stream)),
                  patch.object(receiver, "signal"), patch.object(receiver, "os", wraps=receiver.os) as ops):
                ops.umask = Mock()
                receiver.release()
            files_out = {p.name: p.read_bytes() for p in mig.iterdir()}
            return files_out, psql

    def test_sql_store_and_apply(self):
        sql = b"CREATE TABLE agent.t (id int);\n"
        sha = hashlib.sha256(sql).hexdigest()
        mig, _ = self.simulate_sql(b"sql 017_new.sql " + sha.encode() + b"\n", sql)
        self.assertEqual(mig["017_new.sql"], sql)
        for bad in (b"sql evil.sql " + sha.encode() + b"\n",
                    b"sql 017_new.sql " + b"0" * 64 + b"\n"):
            with self.assertRaises((ValueError, RuntimeError)):
                self.simulate_sql(bad, sql)

        mig, psql = self.simulate_sql(b"sql-apply\n", b"", files={"017_new.sql": "SELECT 1;\n"})
        calls = psql.call_args_list
        self.assertTrue(any("-f" in c.args and "017_new.sql" in c.args[-1] for c in calls))
        self.assertTrue(any("release_migrations" in c.args[-1] and "017_new.sql" in c.args[-1] for c in calls))

        # Already-applied files are skipped entirely.
        _, psql = self.simulate_sql(b"sql-apply\n", b"", files={"017_new.sql": "SELECT 1;\n"},
                                    applied={"017_new.sql"})
        self.assertFalse(any("-f" in c.args for c in psql.call_args_list))

    def test_sql_baseline(self):
        payload = b"001_sessions.sql\n017_new.sql\n"
        sha = hashlib.sha256(payload).hexdigest()
        _, psql = self.simulate_sql(b"sql-baseline " + sha.encode() + b"\n", payload,
                                    files={"017_new.sql": "SELECT 1;\n"})
        inserts = [c.args[-1] for c in psql.call_args_list if "INSERT" in c.args[-1]]
        self.assertEqual(len(inserts), 2)
        self.assertTrue(any("017_new.sql" in i and ",baseline" not in i for i in inserts))

    def test_agent_db_name(self):
        with tempfile.TemporaryDirectory() as d:
            cfg = Path(d) / "postgres.json"
            with patch.object(receiver, "AGENT_DB_CONFIG", cfg):
                with self.assertRaises(RuntimeError):
                    receiver.agent_db()
                cfg.write_text('{"database":"personal_agent"}')
                self.assertEqual(receiver.agent_db(), "personal_agent")
                for bad in ("postgres", "template0", "PG;DROP", "a" * 70):
                    cfg.write_text('{"database":"%s"}' % bad)
                    with self.assertRaises(ValueError):
                        receiver.agent_db()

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
