"""Tests of the schemas and tools/lint.py on small catalogs, one per case in tools/testdata/lint.

Each case file is {"description", "registry", "files", "schema_valid", "lint"}: registry entries merged into a copy of
catalog/registry.json after tools/testdata/lint/_base.json's (test-only dialects, of kinds no codec serves yet), files
written under catalog/embedded over the base's (null removes one), whether the JSON Schemas take them (and, where they
do not, schema_errors: substrings of the validator's report), and the lint problems expected (substrings, one per
problem; [] for none). A case the schemas reject is not linted.

Run: python3 tools/lint_test.py [case names]
"""
import copy, glob, json, os, shutil, subprocess, sys, tempfile

here = os.path.dirname(os.path.abspath(__file__))
repo = os.path.dirname(here)
sys.path.insert(0, here)
import format as fmt  # noqa: E402
import layout  # noqa: E402


def merge(base, over):
    if isinstance(base, dict) and isinstance(over, dict):
        out = dict(base)
        for k, v in over.items():
            out[k] = merge(out.get(k), v)
        return out
    return over


def write(path, doc):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(fmt.canonical(json.dumps(doc, ensure_ascii=False)))


def run(name, case, base):
    root = tempfile.mkdtemp(prefix="lint-")
    try:
        shutil.copytree(os.path.join(repo, "schema"), os.path.join(root, "schema"))
        reg = json.load(open(os.path.join(repo, "catalog", "registry.json")))
        write(os.path.join(root, "catalog", "registry.json"), merge(merge(reg, base.get("registry", {})), case.get("registry", {})))
        files = dict(copy.deepcopy(base["files"]))
        for path, doc in case.get("files", {}).items():
            files[path] = doc if doc is not None else None
        for path, doc in files.items():
            if doc is not None:
                write(os.path.join(root, "catalog", "embedded", path), doc)
        v = subprocess.run(["node", os.path.join(here, "validate.mjs"), os.path.join(root, "schema"), os.path.join(root, "catalog")],
                           capture_output=True, text=True)
        problems = []
        if (v.returncode == 0) != case["schema_valid"]:
            problems.append(f"schema: want valid={case['schema_valid']}, got:\n{v.stdout}{v.stderr}")
            return problems
        if not case["schema_valid"]:
            for want in case.get("schema_errors", []):
                if want not in v.stdout:
                    problems.append(f"schema: missing {want!r} in\n{v.stdout}")
            return problems
        lt = subprocess.run([sys.executable, os.path.join(here, "lint.py"), root], capture_output=True, text=True)
        got = [l.strip() for l in lt.stdout.splitlines()[1:]]
        for want in case["lint"]:
            if not any(want in g for g in got):
                problems.append(f"lint: missing {want!r}")
        if not case["lint"] and lt.returncode != 0 or case["lint"] and len(got) != len(case["lint"]):
            problems.append("lint: got\n  " + "\n  ".join(got) + (lt.stderr and "\n" + lt.stderr))
        return problems
    finally:
        shutil.rmtree(root)


def check_slugs():
    """layout.slug on the ids of testdata/slugs.json (the Go tests check catalog.Slug on the same file)."""
    bad = [(c["id"], layout.slug(c["id"]), c["slug"]) for c in json.load(open(os.path.join(here, "testdata", "slugs.json")))
           if layout.slug(c["id"]) != c["slug"]]
    for i, got, want in bad:
        print(f"FAIL slug({i!r}) = {got!r}, want {want!r}")
    return len(bad)


def main(names):
    base = json.load(open(os.path.join(here, "testdata", "lint", "_base.json")))
    failed = 0
    cases = sorted(glob.glob(os.path.join(here, "testdata", "lint", "[!_]*.json")))
    for f in cases:
        name = os.path.basename(f)[:-5]
        if names and name not in names:
            continue
        problems = run(name, json.load(open(f)), base)
        print(("FAIL " if problems else "ok   ") + name)
        for p in problems:
            print("    " + p.replace("\n", "\n    "))
        failed += bool(problems)
    print(f"{len(cases)} cases: " + ("ok" if not failed else f"{failed} failed"))
    if not names:
        failed += check_slugs()
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
