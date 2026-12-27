"""The public build uses a reserved hostname. Only trusted main builds receive production settings."""
import json
import os
import re
import subprocess
import sys
import tempfile


def config(name, host, zone):
    if not (re.fullmatch(r"[a-z0-9-]{1,63}", name)
            and re.fullmatch(r"[a-z0-9.-]+", host)
            and re.fullmatch(r"[a-z0-9.-]+", zone) and host.endswith("." + zone)):
        raise ValueError("Invalid edge settings")
    return dict(name=name, main="edge/worker.js", compatibility_date="2026-06-01",
                workers_dev=False, preview_urls=False, observability={"enabled": False},
                routes=[dict(pattern=host + "/*", zone_name=zone)],
                assets=dict(directory="dist", binding="ASSETS", run_worker_first=True, html_handling="none"),
                vars={"WEBCHAT_HOST": host})


def main(mode):
    env = os.environ
    if mode == "verify":
        settings = config("test-worker", "chat.example.test", "example.test")
    elif (mode == "deploy" and env.get("GITHUB_EVENT_NAME") in {"workflow_dispatch", "push"}
          and env.get("GITHUB_REF") == "refs/heads/main" and env.get("GITHUB_ACTIONS") == "true"):
        keys = ["WORKER_NAME", "WEBCHAT_HOST", "WEBCHAT_ZONE", "CLOUDFLARE_ACCOUNT_ID", "CLOUDFLARE_API_TOKEN"]
        if not all(env.get(k) for k in keys):
            sys.exit("Missing protected edge settings")
        settings = config(*(env[k] for k in keys[:3]))
    else:
        sys.exit("Unexpected release mode or event")

    with tempfile.NamedTemporaryFile("w", suffix=".json", dir=".") as tmp:
        json.dump(settings, tmp)
        tmp.flush()
        cmd = ["node_modules/.bin/wrangler", "deploy", "--config", tmp.name]
        if mode == "verify":
            cmd.append("--dry-run")
        # Wrangler output can include route names and account identifiers.
        result = subprocess.run(cmd, env=dict(env, WRANGLER_SEND_METRICS="false"),
                                stdout=subprocess.DEVNULL, stderr=subprocess.STDOUT)
        if result.returncode:
            sys.exit("Worker " + mode + " failed")
        print("Worker", mode, "OK")


if __name__ == "__main__":
    main(sys.argv[1])
