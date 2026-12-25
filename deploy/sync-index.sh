#!/bin/zsh
set -eu
cd "$HOME"
/usr/bin/python3 - <<'PY'
import datetime, fcntl, hashlib, json, os, pathlib, subprocess, sys, tempfile

sync_lock = pathlib.Path.home()/".config/personal-agent/index-uploader.lock"
uploader = sync_lock.open("a")
try:
    fcntl.flock(uploader, fcntl.LOCK_EX | fcntl.LOCK_NB)
except BlockingIOError:
    sys.exit(0)

index_dir = pathlib.Path("wiki/.knowledge")
with (index_dir / "refresh.lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_SH)
    index = (index_dir / "index.jsonl").read_bytes()
    report = json.loads((index_dir / "last-run.json").read_text())

rows = [json.loads(line) for line in index.splitlines() if line.strip()]
assert rows and len({row["id"] for row in rows}) == len(rows)
assert all(row["id"] and row["text"] and row["title"] and row["path"] for row in rows)
assert report["agent"] == len(rows)
stamp = datetime.datetime.fromisoformat(report["time"])
assert stamp.tzinfo is not None
watermark = json.dumps({"refreshed_at": stamp.isoformat(),
                        "sha256": hashlib.sha256(index).hexdigest()}) + "\n"
with tempfile.NamedTemporaryFile(mode="w", dir=index_dir, prefix=".w9-watermark-", delete=False) as local:
    local.write(watermark)
os.replace(local.name, index_dir / "index.jsonl.watermark.json")
host = os.getenv("PA_DB_SSH_HOST") or (sync_lock.parent/"db-host").read_text().strip()
if not host or host.startswith("-") or not all(c.isalnum() or c in ".-_" for c in host):
    sys.exit("Invalid database SSH alias")
destination = host + ":/var/lib/personal-agent/wiki/.knowledge/"
ssh = "/usr/bin/ssh -F " + os.path.expanduser("~/.config/personal-agent/ssh.conf")
with tempfile.TemporaryDirectory(prefix="pa-index-sync-") as directory:
    staged = pathlib.Path(directory)
    (staged / "index.jsonl").write_bytes(index)
    (staged / "index.jsonl.watermark.json").write_text(watermark)
    # Publish the expected version first. A partial transfer then holds
    # evaluations until the destination's content matches again.
    for name in ("index.jsonl.watermark.json", "index.jsonl"):
        subprocess.run(["/usr/bin/rsync", "-ci", "--no-whole-file", "--timeout=90",
                        "-e", ssh, "--rsync-path=sudo -n -u personal-agent /usr/bin/rsync",
                        str(staged / name), destination + name], check=True)
PY
