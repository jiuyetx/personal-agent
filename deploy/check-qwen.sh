#!/bin/bash
# Runs synthetic fixtures only. No WeChat polling, no production data copy.
set -euo pipefail
case "${1:-}" in
  "") test_pattern='^TestQwenLive$'; test_timeout=5m ;;
  --bench) test_pattern='^TestQwenLatency$'; test_timeout=10m ;;
  *) echo 'Usage: deploy/check-qwen.sh [--bench]' >&2; exit 2 ;;
esac
cd "$(dirname "$0")/.."
stage=$(mktemp -d)
trap 'rm -f "$stage/check"; rmdir "$stage"' EXIT
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -ldflags="-s -w" -o "$stage/check" ./internal/postgres
COPYFILE_DISABLE=1 tar --no-xattrs -czf - migrations/001_sessions.sql migrations/002_memory.sql migrations/004_vectors.sql migrations/005_conversation_summary.sql testdata/sample.ndjson -C "$stage" check |
ssh -F "$HOME/.config/personal-agent/ssh.conf" "${PA_DB_SSH_HOST:-$(cat "$HOME/.config/personal-agent/db-host")}" 'set -eu
stage=$(mktemp -d)
trap '\''rm -rf -- "$stage"'\'' EXIT
cd "$stage"
tar xzf -
db=pa_qwen_$(openssl rand -hex 8)
sudo -u postgres createdb "$db"
cleanup(){ sudo -u postgres dropdb "$db"; rm -rf -- "$stage"; }
trap cleanup EXIT
sed "s/ON DATABASE personal_agent /ON DATABASE $db /" migrations/001_sessions.sql |sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db"
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/002_memory.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/004_vectors.sql
sudo -u postgres psql -X -q -v ON_ERROR_STOP=1 -d "$db" <migrations/005_conversation_summary.sql
mv testdata/sample.ndjson .
sudo chgrp personal-agent "$stage" check sample.ndjson
chmod 750 "$stage" check
chmod 640 sample.ndjson
sudo -H -u personal-agent env PA_QWEN_TEST_DB="$db" ./check -test.v' " -test.run '$test_pattern' -test.timeout '$test_timeout'"
