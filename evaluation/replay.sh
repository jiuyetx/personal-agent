#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
root="$PWD"
historical=408994a
if [[ $# -gt 1 || ( $# == 1 && $1 != -ollama ) ]]; then
    echo 'Usage: bash evaluation/replay.sh [-ollama]' >&2
    exit 2
fi
snapshot=$(mktemp -d)
# Archives repository objects only. No active process, config or vault is copied.
trap 'python3 -c "import shutil,sys; shutil.rmtree(sys.argv[1])" "$snapshot"' EXIT
git archive "$historical" | tar -xf - -C "$snapshot"
mkdir -p "$snapshot/evaluation/trace"
cp "$root/evaluation/trace/main.go" "$snapshot/evaluation/trace/"
printf 'Baseline %s\n' "$historical"
(cd "$snapshot" && go run ./evaluation/trace "$@")
printf 'Current working tree\n'
go run ./evaluation/trace "$@"
