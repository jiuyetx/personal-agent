"""Generate reviewable Go regression tests from changed, simple predicates."""
import json
import re

# Only emit calls to ordinary, single-argument Go functions, never copied code.
SIGNATURE = re.compile(r"^func ([A-Za-z_]\w*)\((\w+) (string|int)\) bool \{$")
COMMAND = re.compile(r'(\w+)\[0\] == "(/[\w-]+)" && \1\[1\] == "([\w-]+)"')
NUMBER = re.compile(r"return (\w+) (>=|<=|>|<) (-?\d+)$")


def samples(arg, kind, body):
    if kind == "string":
        match = COMMAND.search(body)
        if match and f"{match[1]} := strings.Fields({arg})" in body:
            first, second = match[2], match[3]
            return [("", False), (first, False), (first + "\t" + second, True),
                    (first + " " + second + "x", False)]
        if 'mime.ParseMediaType(' in body and '"text/event-stream"' in body and 'params["q"]' in body:
            return [("text/event-stream;q=0.5", True), ("text/event-stream;q=1.1", False),
                    ("text/event-stream;q=bad", False), ("text/plain, TEXT/EVENT-STREAM", True)]
    match = NUMBER.fullmatch(body.strip())
    if kind == "int" and match and match[1] == arg:
        limit = int(match[3])
        if abs(limit) < 2**31-1:
            return [(n, {"<": n < limit, "<=": n <= limit, ">": n > limit, ">=": n >= limit}[match[2]])
                    for n in (limit - 1, limit, limit + 1)]
    return []


def examples(path, source, changes):
    if not path.endswith(".go"):
        return
    for start, line in enumerate(source):
        signature = SIGNATURE.fullmatch(line)
        if not signature:
            continue
        end = next((i for i in range(start + 1, min(start + 100, len(source))) if source[i] == "}"), None)
        if not end or not changes.intersection(range(start + 1, end + 2)):
            continue
        name, arg, kind = signature.groups()
        cases = samples(arg, kind, "\n".join(source[start + 1:end]))
        if not cases:
            continue
        rows = "\n".join(f"\t\t{json.dumps(value)}: {json.dumps(want)}," for value, want in cases)
        yield f"""// {path}:{start + 1} · 在同包 _test.go 中引入 testing
func TestPR_{name}(t *testing.T) {{
    for input, want := range map[{kind}]bool{{
{rows}
    }} {{
        if got := {name}(input); got != want {{
            t.Errorf("input=%v got=%v want=%v", input, got, want)
        }}
    }}
}}"""
