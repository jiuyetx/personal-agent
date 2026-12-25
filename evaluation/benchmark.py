#!/usr/bin/env python3
"""Summarize latency samples from deploy/check-qwen.sh --bench."""
import argparse
import math
from pathlib import Path
import re
import sys

SAMPLE = re.compile(r"\bPERF (search|chat|rag|rag_c2) (-?\d+) ([\d.]+) (true|false) (true|false)$")
QUEUE = re.compile(r"\bPERF_QUEUE (chat|rag|rag_c2) (-?\d+) (\d+) (\d+)$")
WALL = re.compile(r"\bPERF_WALL (search|chat|rag|rag_c2) ([\d.]+)$")
SCENARIOS = {
    "search": ("离线检索", 1),
    "chat": ("持久对话", 1),
    "rag": ("RAG 问答", 1),
    "rag_c2": ("RAG 问答", 2),
}


def queue_samples(lines):
    waits = {name: {} for name in SCENARIOS}
    for line in lines:
        if match := QUEUE.search(line.rstrip()):
            route, idx, ms, calls = match.groups()
            i = int(idx)
            if i < 0:
                continue
            if i >= 30 or i in waits[route] or int(calls) < 1:
                raise ValueError(f"invalid queue sample {route}/{i}")
            waits[route][i] = int(ms)
    return waits


def load(lines):
    samples = {name: {} for name in SCENARIOS}
    wall = {}
    for line in lines:
        if match := SAMPLE.search(line.rstrip()):
            route, index, ms, command, quality = match.groups()
            index = int(index)
            if index >= 0:
                if index in samples[route] or quality == "true" and command != "true":
                    raise ValueError(f"invalid or duplicate sample {route}/{index}")
                samples[route][index] = float(ms), command == "true", quality == "true"
        elif match := WALL.search(line.rstrip()):
            route, ms = match.groups()
            if route in wall:
                raise ValueError(f"duplicate wall time for {route}")
            wall[route] = float(ms) / 1000
    for route in SCENARIOS:
        if set(samples[route]) != set(range(30)) or wall.get(route, 0) <= 0:
            raise ValueError(f"incomplete run for {route}")
    return samples, wall


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("samples", type=Path)
    parser.add_argument("--watts", type=float, default=50, help="assumed incremental power on the Mac")
    parser.add_argument("--yuan-per-kwh", type=float, default=0.80, help="assumed electricity price")
    parser.add_argument("--check", action="store_true", help="Require at least 27 of 30 concurrent RAG answers to pass")
    args = parser.parse_args()
    if any(not math.isfinite(v) or v < 0 for v in (args.watts, args.yuan_per_kwh)):
        parser.error("power and price must be finite and nonnegative")
    try:
        with args.samples.open() as file:
            samples, wall = load(file)
            file.seek(0)
            waits = queue_samples(file)
    except (OSError, ValueError) as err:
        sys.exit(str(err))

    print("| 场景 | 并发 | 命令成功 | 答案达标 | P50 ms | P95 ms | 达标请求/秒 | 估算推理电费/千次达标 |")
    print("| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |")
    for route, (label, concurrency) in SCENARIOS.items():
        rows = samples[route].values()
        latencies = sorted(ms for ms, _, quality in rows if quality)
        n = len(latencies)

        def percentile(q):
            return f"{latencies[math.ceil(n * q) - 1]:.2f}" if n else "—"

        count = sum(command for _, command, _ in rows)
        energy = f"¥{(args.watts * wall[route] * args.yuan_per_kwh / (3600 * n)):.4f}" if n and route != "search" else "—"
        print(f"| {label} | {concurrency} | {count}/30 | {n}/30 | {percentile(0.5)} | {percentile(0.95)} | {n / wall[route]:.2f} | {energy} |")

    for name, values in waits.items():
        if values:
            p95 = sorted(values.values())[math.ceil(len(values)*.95) - 1]
            print(f"{name} 网关累计排队 P95 {p95} ms，收到排队信息 {len(values)}/30。")
    if args.check and sum(q for _, _, q in samples["rag_c2"].values()) < 27:
        sys.exit("双并发 RAG 未达到 27/30")


if __name__ == "__main__":
    main()
