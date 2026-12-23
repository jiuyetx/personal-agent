#!/bin/zsh
set -eu
cd "$HOME"
index=wiki/.knowledge/index.jsonl
/usr/bin/python3 - "$index" <<'PY'
import sys,json
rows=[json.loads(x) for x in open(sys.argv[1]) if x.strip()]
assert rows and len({r['id'] for r in rows})==len(rows)
assert all(r['id'] and r['text'] and r['title'] and r['path'] for r in rows)
PY
/usr/bin/rsync -ci --no-whole-file --timeout=90 -e "/usr/bin/ssh -F $HOME/.config/personal-agent/ssh.conf" --rsync-path="sudo -n -u personal-agent /usr/bin/rsync" "$index" osaka-db:/var/lib/personal-agent/wiki/.knowledge/index.jsonl
