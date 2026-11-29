"""Writes catalog and schema JSON in the canonical form lint checks.

Run: python3 tools/format.py [files or directories ...]   (default: catalog and schema)

Canonical form: 2-space indent, keys in the file's order, no ASCII escaping, a final newline. A value goes on one
line when that line, with its indent and key, fits in 120 columns; an array of scalars and a price table row (a
member of a "rows" array) go on one line always.
"""
import json, os, sys

WIDTH = 120


def scalar(v):
    return not isinstance(v, (dict, list))


def one_line(v):
    if isinstance(v, dict):
        return "{" + ", ".join(json.dumps(k, ensure_ascii=False) + ": " + one_line(x) for k, x in v.items()) + "}"
    if isinstance(v, list):
        return "[" + ", ".join(one_line(x) for x in v) + "]"
    return json.dumps(v, ensure_ascii=False)


def render(v, indent=0, key=None, row=False):
    pad = " " * indent
    if row or scalar(v) or (isinstance(v, list) and all(map(scalar, v))):
        return one_line(v)
    if indent + len(one_line(v)) + (len(key) + 4 if key else 0) <= WIDTH:
        return one_line(v)
    inner = " " * (indent + 2)
    if isinstance(v, list):
        if not v:
            return "[]"
        return "[\n" + ",\n".join(inner + render(x, indent + 2, row=key == "rows") for x in v) + "\n" + pad + "]"
    if not v:
        return "{}"
    return "{\n" + ",\n".join(inner + json.dumps(k, ensure_ascii=False) + ": " + render(x, indent + 2, key=k)
                             for k, x in v.items()) + "\n" + pad + "}"


def canonical(text):
    return render(json.loads(text)) + "\n"


def files(args):
    for a in args:
        if os.path.isdir(a):
            for d, _, fs in os.walk(a):
                for f in sorted(fs):
                    if f.endswith(".json"):
                        yield os.path.join(d, f)
        else:
            yield a


if __name__ == "__main__":
    args = sys.argv[1:] or [os.path.join(os.path.dirname(__file__), "..", n) for n in ("catalog", "schema")]
    for f in files(args):
        text = open(f, encoding="utf-8").read()
        out = canonical(text)
        if out != text:
            open(f, "w", encoding="utf-8").write(out)
