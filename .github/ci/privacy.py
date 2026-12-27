"""Fail closed without displaying the matching values in public logs."""
from ipaddress import IPv4Address
from pathlib import Path
import re
import subprocess

PRIVATE = re.compile(
    r"^ios/(?:Config/Local\.xcconfig$|.*\.(?:p8|mobileprovision|ipa)$|(?:.*/)?(?:xcuserdata|DerivedData|\.build|[^/]+\.xcarchive)/)|"
    r"^web/(?:(?:.*/)?(?:deploy|private|dist|node_modules|test-results|playwright-report)/|.*(?:deploy|runbook)[^/]*\.md$)|"
    r"(^|/)(\.env($|\.)|\.dev\.vars|\.ssh/|\.cloudflared/|\.wrangler/|credentials|"
    r"wrangler.*\.(toml|jsonc?)$|id_(rsa|ed25519)|[^/]+\.(pem|key|pfx|p12|dump|sqlite|log|jsonl)$|"
    r"(docs|deploy)/private/|docs/([^/]*deploy[^/]*|webchat|cloud-ollama|oracle-actions)\.md$|"
    r"deploy/webchat/.*\.(service|sh|py|ya?ml)$)", re.I)
CREDENTIAL = re.compile(
    r"-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|(?:github_pat_|gh[pousr]_|sk-)[\w-]{24,}|"
    r"(?<!\w)AKIA[A-Z0-9]{16}\b|(?:postgres(?:ql)?|https?)://[^/\s:@]+:[^/\s@]+@|"
    r"/[U]sers/[^/\s]+/|[\w.-]+@(?:\d{1,3}\.){3}\d{1,3}\b")
ADDRESS = re.compile(r"(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?![\w.])")


def sensitive(line):
    if CREDENTIAL.search(line):
        return True
    # SVG path coordinates can contain four adjacent decimal components.
    line = re.sub(r'<path d="[A-Za-z0-9 ,.+-]+"', '', line)
    for value in ADDRESS.findall(line):
        if value in {"100.64.0.0", "10.0.0.1"}:  # CGNAT range and test peer
            continue
        try:
            addr = IPv4Address(value)
        except ValueError:
            continue
        if not (addr.is_loopback or addr.is_unspecified or addr.is_multicast):
            return True
    return False


def check():
    names = subprocess.check_output(["git", "ls-files", "-z"]).decode().split("\0")
    bad = 0
    for index, name in enumerate(names[:-1]):
        path = Path(name)
        if path.is_symlink() or not path.is_file() or (PRIVATE.search(name) and name != ".env.example"):
            print("Blocked file at index", index)
            bad += 1
            continue
        with path.open(encoding="utf8", errors="replace") as src:
            for number, line in enumerate(src, 1):
                if sensitive(line):
                    print("Check tracked file", index, "line", number)
                    bad += 1
                    break
    if bad:
        raise SystemExit("Remove private files or values before publishing (indices use git ls-files -z, zero based).")
    print("Public file check passed")


if __name__ == "__main__":
    check()
