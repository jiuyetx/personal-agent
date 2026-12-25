#!/bin/bash
# Run from the configured development Mac. All remote fixtures use disposable
# databases and simulated WeChat delivery. No service restart or deployment.
set -euo pipefail
cd "$(dirname "$0")/.."
case "${1:-}" in
    "") full=false ;;
    --full) full=true ;;
    *) echo 'Usage: deploy/check-coach.sh [--full]' >&2; exit 2 ;;
esac
stage=$(mktemp -d)
trap 'rm -f "$stage/offline.json" "$stage/postgres.log" "$stage/benchmark.log"; rmdir "$stage"' EXIT

go vet ./...
go test -race -count=1 ./...
python3 evaluation/run.py > "$stage/offline.json" || { cat "$stage/offline.json"; exit 1; }
python3 - "$stage/offline.json" <<'PY'
import json, sys
with open(sys.argv[1]) as source:
    run = json.load(source)
print(f"Offline evaluation {run['passed']}/{run['total']}")
if run["passed"] != run["total"] or run["total"] < 64:
    sys.exit("Incomplete offline regression")
PY

./deploy/check-learning.sh | tee "$stage/postgres.log"
# A stale -test.run pattern must never silently drop an integration test.
expected=$(go test -list '^Test.*Postgres$' ./internal/wechat | grep '^Test.*Postgres$')
for test in $expected; do
    grep -q "^--- PASS: $test " "$stage/postgres.log" || { echo "Missing result for $test" >&2; exit 1; }
done
for suite in w12 w13; do
    python3 evaluation/w12.py --suite "$suite" --regression
done

if "$full"; then
    "${PA_OCR_PYTHON:-python3}" deploy/check-screenshot.py
    PA_W7_EMBED=1 go test -count=1 -v ./internal/reviewrag -run '^TestAssessment$'
    PA_W8_LIVE=1 go test -count=1 -timeout=6m -v ./cmd/ollama-bridge -run '^TestW8Live$'
    ./deploy/check-qwen.sh --bench > "$stage/benchmark.log" || { tail -30 "$stage/benchmark.log"; exit 1; }
    python3 evaluation/benchmark.py --check "$stage/benchmark.log"
fi
