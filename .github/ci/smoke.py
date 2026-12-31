"""Compare a release to its tested artifact without printing private endpoints."""
import os
from pathlib import Path
import re
import subprocess
import time


def matches(host, path, code, expected=None):
    result = subprocess.run(
        ["curl", "-q", "--silent", "--max-time", "10", "--compressed",
         "--max-filesize", "5000000", "--write-out", "%{http_code}", "https://" + host + path],
        capture_output=True, env={"PATH": os.environ["PATH"]})
    return (result.returncode == 0 and result.stdout[-3:] == str(code).encode()
            and (expected is None or result.stdout[:-3] == expected))


def main():
    host = os.environ["WEBCHAT_HOST"]
    if not re.fullmatch(r"[a-z0-9.-]+", host):
        raise SystemExit("Invalid host")
    dist = Path("dist")
    index = (dist / "index.html").read_bytes()
    checks = [(path, 200, index) for path in ("/chat", "/trace")]
    checks.extend(("/" + file.relative_to(dist).as_posix(), 200, file.read_bytes())
                  for file in sorted(dist.rglob("*")) if file.is_file() and file != dist / "index.html")
    checks.extend((path, 401, None) for path in (
        "/v1/session", "/v1/conversations", "/v1/timeline", "/v1/followups", "/v1/push", "/v1/traces",
        "/v1/traces/metrics", "/v1/workflows", "/v1/knowledge", "/v1/workflow-metrics",
    ))
    for delay in (0, 3, 6, 12, 24, 45):
        time.sleep(delay)
        for i, check in enumerate(checks):
            if not matches(host, *check):
                break
        else:
            print("Live release verified:", len(checks), "checks")
            return
    raise SystemExit(f"Live release verification failed at check {i + 1}")


if __name__ == "__main__":
    main()
