#!/usr/bin/env python3
"""Run the offline agent evaluation and emit one machine-readable report."""
import json
from pathlib import Path
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
SUITES = ("TestEvalRetrieval", "TestEvalAnswer", "TestEvalPlanner")


def main():
    run = subprocess.run(
        ["go", "test", "-json", "-count=1", "./internal/evaluation", "-run", "^TestEval"],
        cwd=ROOT, stdout=subprocess.PIPE, text=True, check=False,
    )
    cases = {}
    for line in run.stdout.splitlines():
        event = json.loads(line)
        name = event.get("Test", "")
        if name.partition("/")[0] in SUITES and "/" in name:
            if event["Action"] in ("pass", "fail", "skip"):
                cases[name] = event["Action"]
        if event["Action"] == "output" and run.returncode:
            sys.stderr.write(event.get("Output", ""))
    suites = {}
    for suite in SUITES:
        outcomes = [v for k, v in cases.items() if k.startswith(suite + "/")]
        suites[suite] = {status: outcomes.count(status) for status in ("pass", "fail", "skip")}
    passed = sum(v == "pass" for v in cases.values())
    ok = run.returncode == 0 and 50 <= len(cases) <= 100 and passed == len(cases)
    ok = ok and all(s["pass"] for s in suites.values())
    print(json.dumps({"ok": ok, "total": len(cases), "passed": passed, "suites": suites, "cases": cases}, indent=2))
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
