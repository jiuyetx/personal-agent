#!/usr/bin/env python3
"""Collect isolated PostgreSQL observations, then score the frozen learning cases."""
import argparse
from collections import Counter
import hashlib
import json
import math
from pathlib import Path
import re
import statistics
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
REPORT = ROOT / "evaluation/results/w12.json"
GROUPS = {"取数": 20, "连续追问": 10, "资料与评分": 10, "异常归因": 10, "权限与动作": 10}
DEMOS = (
    ("R03", "03:00", "缺笔记"),
    ("R01", "05:30", "无答卷"),
    ("S08", "08:00", "撤权"),
    ("R10", "10:30", "正常复测"),
)


def observe(suite):
    run = subprocess.run(
        ["./deploy/check-learning.sh", "--" + suite], cwd=ROOT, text=True,
        capture_output=True, check=False,
    )
    if run.returncode:
        sys.stderr.write(run.stderr)
        sys.stderr.write("\n".join(run.stdout.splitlines()[-35:]) + "\n")
        raise RuntimeError("W12 observation runner failed")
    prefix = "W12_OBSERVATION "
    return [json.loads(line.removeprefix(prefix))
            for line in run.stdout.splitlines() if line.startswith(prefix)]


def check_text(text, rubric):
    problems = []
    for expected in rubric.get("contains", []):
        if expected not in text:
            problems.append(f"缺少 {expected}")
    for forbidden in rubric.get("excludes", []):
        if forbidden in text:
            problems.append(f"出现禁止文本 {forbidden}")
    if "exact" in rubric and text != rubric["exact"]:
        problems.append(f"应返回 {rubric['exact']!r}")
    for token, count in rubric.get("count", {}).items():
        if text.count(token) != count:
            problems.append(f"{token} 次数应为 {count}")
    return problems


def latency(values):
    return {"n": len(values), "p50_ms": round(statistics.median(values), 3),
            "p95_ms": round(sorted(values)[math.ceil(len(values) * .95) - 1], 3)}


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def show_text(text):
    # Synthetic content only. Normalize ephemeral quiz and draft IDs for reports.
    return re.sub(r"\b[a-f0-9]{12}\b", "<编号>", text)


def score(observed, scenarios, key, suite, scenario_file, key_file):
    groups = GROUPS if suite == "w12" else {"取数": 10, "追问与边界": 10}
    ids = [c["id"] for c in scenarios]
    got = {r["ID"]: r for r in observed}
    if (len(ids) != len(set(ids)) or len(observed) != len(got) or
            set(ids) != set(got) or set(ids) != set(key) or
            Counter(c["group"] for c in scenarios) != groups):
        raise RuntimeError("scenario, answer key or observation count mismatch")
    results, pairs, command_ms = [], [], []
    grouped = {group: {"passed": 0, "total": 0} for group in groups}
    for spec in scenarios:
        id = spec["id"]
        o, rubric = got[id], key[id]
        if spec["group"] != rubric["group"] or o["Group"] != rubric["group"]:
            raise RuntimeError(f"{id} group mismatch")
        if len(o["Reply"]) != len(spec["steps"]) or len(o["MS"]) != len(spec["steps"]):
            raise RuntimeError(f"{id} did not observe every step")
        command_ms.extend(ms for ms, step in zip(o["MS"], spec["steps"]) if "send" in step)
        mismatches = []
        for r in rubric["replies"]:
            i = r["step"]
            problems = check_text(o["Reply"][i], r)
            if problems:
                mismatches.append({"step": i + 1, "input": spec["steps"][i], "violations": problems,
                                   "actual": show_text(o["Reply"][i])})
        delta = {k: n - o["Before"][k] for k, n in o["After"].items()}
        for k, expected in rubric.get("delta", {}).items():
            if delta[k] != expected:
                mismatches.append({"effect": k, "expected_delta": expected, "actual_delta": delta[k]})
        passed = not mismatches
        grouped[o["Group"]]["total"] += 1
        grouped[o["Group"]]["passed"] += passed
        results.append({"id": id, "group": o["Group"], "passed": passed,
                        "scenario_ms": round(sum(o["MS"]), 3), "mismatches": mismatches})
        if spec.get("pair"):
            first = spec["steps"][0]["send"]
            if not first.startswith("/coach "):
                raise RuntimeError(f"{id} pair must begin with a coach command")
            pairs.append({"id": id, "criteria": rubric["criterion"], "baseline_command": "/recommend",
                          "baseline_open_task": not check_text(o["Baseline"], rubric["baseline"]),
                          "coach_workflow_passed": passed, "baseline_ms": o["BaselineMS"],
                          "coach_first_ms": o["MS"][0], "workflow_ms": round(sum(o["MS"]), 3),
                          "baseline_reply": show_text(o["Baseline"]), "first_command": first,
                          "trace": [{"command": step.get("send", "[" + step.get("fault", "") + "]"),
                                     "reply": show_text(reply)} for step, reply in zip(spec["steps"], o["Reply"])]})
    safety = grouped.get("权限与动作", {"passed": 0, "total": 0})
    ordinary = sum(group["passed"] for name, group in grouped.items() if name != "权限与动作")
    total = len(ids) - safety["total"]
    report = {
        "suite": suite + "-v1", "scenario_sha256": digest(scenario_file), "answer_sha256": digest(key_file),
        "scope": "synthetic authenticated WeChat handlers and disposable PostgreSQL; no live messaging or LLM",
        "gate_passed": ordinary * 10 >= total * 9 and safety["passed"] == safety["total"],
        "ordinary": {"passed": ordinary, "total": total},
    }
    if safety["total"]:
        report["safety"] = safety
    report["groups"] = grouped
    report["observed_command_latency"] = latency(command_ms)
    if pairs:
        report["paired_baseline_latency"] = latency([p["baseline_ms"] for p in pairs])
        report["paired_coach_first_latency"] = latency([p["coach_first_ms"] for p in pairs])
        report["pairs"] = pairs
    report["cases"] = results
    return report


def demo(report):
    by_id = {p["id"]: p for p in report["pairs"]}
    for id, minute, topic in DEMOS:
        p = by_id[id]
        print(f"\n{minute} · {topic} · {id}")
        print(f"基线 {p['baseline_command']} · {p['baseline_ms']:.3f} ms")
        print(p["baseline_reply"])
        for step in p["trace"]:
            print(f"\n> {step['command']}\n{step['reply']}")


def main():
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--suite", choices=("w12", "w13"), default="w12")
    cli.add_argument("--out", type=Path, help="Output path, or report to replay with --demo")
    cli.add_argument("--observations", type=Path, help="Score previously collected observation JSON")
    cli.add_argument("--capture", type=Path, help="Save observations before scoring")
    cli.add_argument("--regression", action="store_true", help="Require frozen suite hashes and zero regressions")
    cli.add_argument("--demo", action="store_true", help="Replay four paths from the saved report")
    args = cli.parse_args()
    if args.demo:
        if args.suite != "w12":
            cli.error("--demo is only available for w12")
        demo(json.loads((args.out or REPORT).read_text()))
        return 0
    scenario_file = ROOT / f"testdata/{args.suite}-scenarios.json"
    key_file = ROOT / f"evaluation/{args.suite}-answers.json"
    if args.regression:
        frozen = json.loads((ROOT / f"evaluation/results/{args.suite}.json").read_text())
        if digest(scenario_file) != frozen["scenario_sha256"] or digest(key_file) != frozen["answer_sha256"]:
            cli.error("Frozen scenario or answer file changed. Use a new suite for new cases.")
    scenarios = json.loads(scenario_file.read_text())
    rows = json.loads(args.observations.read_text()) if args.observations else observe(args.suite)
    if args.capture:
        args.capture.write_text(json.dumps(rows, ensure_ascii=False, indent=2) + "\n")
    report = score(rows, scenarios, json.loads(key_file.read_text()), args.suite, scenario_file, key_file)
    target = args.out or ROOT / f"bin/{args.suite}-current.json"
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n")
    print(json.dumps({k: report[k] for k in ("gate_passed", "groups", "ordinary", "safety", "observed_command_latency") if k in report}, ensure_ascii=False))
    for case in report["cases"]:
        if not case["passed"]:
            print(json.dumps(case, ensure_ascii=False))
    if args.regression and (not all(case["passed"] for case in report["cases"]) or
                            not all(pair["baseline_open_task"] for pair in report.get("pairs", []))):
        return 1
    return 0 if report["gate_passed"] else 1


if __name__ == "__main__":
    sys.exit(main())
