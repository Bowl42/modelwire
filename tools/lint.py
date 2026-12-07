"""Checks the catalog's rules that JSON Schema cannot: references, file names, sites, offers, constraint targets, price rules.

The data tree is catalog/embedded (<provider>/provider.json, models, offers); the vocabulary it uses is catalog/registry.json.

Run: python3 tools/lint.py [repo root]
"""
import datetime, glob, json, os, re, sys
from decimal import Decimal
from zoneinfo import ZoneInfo

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import format as fmt  # noqa: E402
from layout import slug  # noqa: E402

root = sys.argv[1] if len(sys.argv) > 1 else "."
cat = os.path.join(root, "catalog", "embedded")
SCHEMAS = {n: json.load(open(os.path.join(root, f"schema/{n}.schema.json"))) for n in ("model", "common", "offer")}
model_props = SCHEMAS["model"]["properties"]


def deref(node, here="model"):
    while "$ref" in node or ("allOf" in node and "properties" not in node and "$ref" in node["allOf"][0]):
        if "$ref" not in node:
            node = node["allOf"][0]
        ref = node["$ref"]
        file, _, frag = ref.partition("#")
        here = file.replace(".schema.json", "") if file else here
        node = SCHEMAS[here]
        for part in frag.strip("/").split("/"):
            if part:
                node = node[part]
    return node, here


def path_ok(path):
    """A path through the model schema: object fields, then optionally one value of an array of names or of
    objects with a name (tools.client.computer, structured_output.formats.json_schema)."""
    if path == "model" or path.startswith("request_fields.") and len(path) > len("request_fields."):
        return True
    node, here = SCHEMAS["model"], "model"
    parts = path.split(".")
    for i, part in enumerate(parts):
        node, here = deref(node, here)
        props = node.get("properties", {})
        if part in props:
            node = props[part]
            continue
        if node.get("type") == "object" and (node.get("additionalProperties") not in (None, False)
                                             or node.get("patternProperties")):
            return i == len(parts) - 1
        if node.get("type") == "array":
            item, ihere = deref(node.get("items", {}), here)
            if part in item.get("properties", {}) and "name" not in item.get("properties", {}):
                node, here = item["properties"][part], ihere  # a field of every member (prices.effective_until)
                continue
        if node.get("type") == "array" and i == len(parts) - 1:
            item, _ = deref(node.get("items", {}), here)
            if "enum" in item:
                return part in item["enum"]
            if "name" in item.get("properties", {}):
                return True  # a member named part
            return item.get("type") == "string" and "enum" not in item
        return False
    return True


errs = []
REG = json.load(open(os.path.join(root, "catalog", "registry.json")))
OPS = {"number": {">", ">=", "<", "<=", "=="}, "string": {"is", "is_not", "in", "not_in"}, "set": {"has", "lacks"},
       "time": {"within"}}
KIND = {d: x["kind"] for d, x in REG["dialects"].items()}
# the kinds of dialect that serve a model's task (the others serve its files, batches, listings or token counts)
GENERATION_KINDS = {"chat", "images", "image_prompts", "videos", "speech", "transcriptions", "embeddings"}
# a task only a dialect of this kind, or a chat dialect with audio in or out, serves
TASK_KINDS = {"text_to_speech": "speech", "speech_to_text": "transcriptions", "speech_translation": "transcriptions",
              "embedding": "embeddings"}
# ISO 15924 script codes (https://www.unicode.org/iso15924/iso15924-codes.html), Qaaa-Qabx private use included
ISO15924 = set("""Adlm Afak Aghb Ahom Arab Aran Armi Armn Avst Bali Bamu Bass Batk Beng Bhks Blis Bopo Brah Brai Bugi Buhd
Cakm Cans Cari Cham Cher Chis Chrs Cirt Copt Cpmn Cprt Cyrl Cyrs Deva Diak Dogr Dsrt Dupl Egyd Egyh Egyp Elba Elym Ethi
Gara Geok Geor Glag Gong Gonm Goth Gran Grek Gujr Gukh Guru Hanb Hang Hani Hano Hans Hant Hatr Hebr Hira Hluw Hmng Hmnp
Hrkt Hung Inds Ital Jamo Java Jpan Jurc Kali Kana Kawi Khar Khmr Khoj Kitl Kits Knda Kore Kpel Krai Kthi Lana Laoo Latf
Latg Latn Leke Lepc Limb Lina Linb Lisu Loma Lyci Lydi Mahj Maka Mand Mani Marc Maya Medf Mend Merc Mero Mlym Modi Mong
Moon Mroo Mtei Mult Mymr Nagm Nand Narb Nbat Newa Nkdb Nkgb Nkoo Nshu Ogam Olck Onao Orkh Orya Osge Osma Ougr Palm Pauc
Pcun Pelm Perm Phag Phli Phlp Phlv Phnx Piqd Plrd Prti Psin Ranj Rjng Rohg Roro Runr Samr Sara Sarb Saur Sgnw Shaw Shrd
Shui Sidd Sidt Sind Sinh Sogd Sogo Sora Soyo Sund Sunu Sylo Syrc Syre Syrj Syrn Tagb Takr Tale Talu Taml Tang Tavt Tayo
Telu Teng Tfng Tglg Thaa Thai Tibt Tirh Tnsa Todr Tols Toto Tutg Ugar Vaii Visp Vith Wara Wcho Wole Xpeo Xsux Yezi Yiii
Zanb Zinh Zmth Zsye Zsym Zxxx Zyyy Zzzz""".split()) | {f"Qa{a}{b}" for a in "ab" for b in "abcdefghijklmnopqrstuvwxyz"
                                                         if a == "a" or b <= "x"}


def alias_ids(m):
    return [a if isinstance(a, str) else a["id"] for a in m.get("aliases", [])]


def rel(f):
    return os.path.relpath(f, cat)


# ---------------------------------------------------------------- conditions

def values(c):
    """The set of strings a string condition admits, and whether it is the complement."""
    if c["op"] == "is":
        return {c["string"]}, False
    if c["op"] == "in":
        return set(c["strings"]), False
    if c["op"] == "is_not":
        return {c["string"]}, True
    if c["op"] == "not_in":
        return set(c["strings"]), True
    return None


def interval(c):
    """(low, low_included, high, high_included) of a numeric condition."""
    n, inf = Decimal(c["number"]), Decimal("Infinity")
    if c.get("number_max") and c["op"] == ">":
        n = Decimal(c["number_max"])  # an open boundary: the condition holds only above its whole range
    return {">": (n, False, inf, False), ">=": (n, True, inf, False), "<": (-inf, False, n, False),
            "<=": (-inf, False, n, True), "==": (n, True, n, True)}[c["op"]]


def overlap(x, y):
    lo, lo_in = max((x[0], x[1]), (y[0], y[1]), key=lambda t: (t[0], not t[1]))
    hi, hi_in = min((x[2], x[3]), (y[2], y[3]), key=lambda t: (t[0], t[1]))
    return lo < hi or (lo == hi and lo_in and hi_in)


def exclusive(a, b):
    """Two conditions that cannot both hold."""
    if a["attr"] != b["attr"]:
        return False
    if {a["op"], b["op"]} == {"has", "lacks"}:
        return a.get("string") == b.get("string")
    if "number" in a and "number" in b:
        return not overlap(interval(a), interval(b))
    if "attr_value" in a and a.get("attr_value") == b.get("attr_value"):
        # both compare attr with the same other attribute: compare attr - attr_value with 0
        return not overlap(interval(dict(a, number="0")), interval(dict(b, number="0")))
    va, vb = values(a), values(b)
    if va and vb:
        (sa, na), (sb, nb) = va, vb
        if not na and not nb:
            return not (sa & sb)
        if not na and nb:
            return sa <= sb
        if na and not nb:
            return sb <= sa
    return False


UTC = datetime.timezone.utc
NEVER, FOREVER = datetime.datetime.min.replace(tzinfo=UTC), datetime.datetime.max.replace(tzinfo=UTC)


def date_only(s):
    return "T" not in s


def instant(s, tz, end=False):
    """An instant (common.schema.json $defs.instant) as a UTC datetime: a start is its first moment; an end is
    exclusive, so a date or month ends after its last day. A date or month is in tz (None: unstated, read as UTC)."""
    if not date_only(s):
        t = datetime.datetime.fromisoformat(s.replace("Z", "+00:00"))
        return t.astimezone(UTC)
    zone = ZoneInfo(tz) if tz else UTC
    if len(s) == 7:
        y, mo = int(s[:4]), int(s[5:])
        t = datetime.datetime(y, mo, 1, tzinfo=zone)
        if end:
            t = datetime.datetime(y + mo // 12, mo % 12 + 1, 1, tzinfo=zone)
    else:
        t = datetime.datetime.fromisoformat(s).replace(tzinfo=zone)
        if end:
            t += datetime.timedelta(days=1)
    return t.astimezone(UTC)


def span(r):
    """The UTC interval [from, until) of a rule (or book) in effect; zone from r's time_zone."""
    tz = r.get("time_zone")
    lo = instant(r["effective_from"], tz) if "effective_from" in r else NEVER
    hi = instant(r["effective_until"], tz, end=True) if "effective_until" in r else FOREVER
    return lo, hi


def dates_meet(a, b):
    """Two rules whose times in effect overlap."""
    (alo, ahi), (blo, bhi) = span(a), span(b)
    return max(alo, blo) < min(ahi, bhi)


def covered(lo, hi, rs):
    """The rules' times in effect together cover every moment from lo to hi."""
    at = lo
    for rlo, rhi in sorted(span(r) for r in rs):
        if rlo > at:
            break
        at = max(at, rhi)
        if at >= hi:
            return True
    return False


def check_prices(where, prices, ctx):
    """Rules for one meter with equally many conditions that can hold together must agree."""
    if not prices:
        return
    book_tz = prices.get("time_zone")
    rules = [dict(r, meter=m, **({"time_zone": book_tz} if book_tz and "time_zone" not in r else {}))
             for r in prices["rules"] for m in (r["meter"] if isinstance(r["meter"], list) else [r["meter"]])]
    dated = lambda x: [x[k] for k in ("effective_from", "effective_until") if k in x]
    if book_tz and not any(date_only(v) for x in [prices] + [r for r in prices["rules"] if "time_zone" not in r]
                           for v in dated(x)):
        errs.append(f"{where}: book has a time zone but no date-only instants")
    lo, hi = span(prices)
    if lo >= hi:
        errs.append(f"{where}: book ends before it starts")
    for r in prices["rules"]:
        if "time_zone" in r and not any(date_only(v) for v in dated(r)):
            errs.append(f"{where}: {r['meter']} rule has a time zone but no date-only dates")
    for r in rules:
        check_conditions(where, r.get("when", []), ctx)
        rlo, rhi = span(r)
        if rlo >= rhi:
            errs.append(f"{where}: {r['meter']} rule ends before it starts")
    for a in prices.get("adjustments", []) + prices.get("allowances", []) + prices.get("unbilled", []):
        check_conditions(where, a.get("when", []), ctx)
    for r in rules:
        for x in r.get("minimum_varies_by", []):
            if not x.startswith("parameters.") and registered_attr(x) is None:
                errs.append(f"{where}: {r['meter']} minimum varies by unknown attr {x}")
    for i, a in enumerate(rules):
        for b in rules[i + 1:]:
            if a["meter"] != b["meter"] or len(a.get("when", [])) != len(b.get("when", [])) or a.get("above") != b.get("above"):
                continue
            if any(exclusive(x, y) for x in a.get("when", []) for y in b.get("when", [])):
                continue
            if not dates_meet(a, b):
                continue
            both = a.get("when", []) + [c for c in b.get("when", []) if c not in a.get("when", [])]
            key_c = lambda c: json.dumps(c, sort_keys=True)
            union = {key_c(c) for c in both}
            (alo, ahi), (blo, bhi) = span(a), span(b)
            if len(both) > len(a.get("when", [])) and covered(max(alo, blo), min(ahi, bhi), [
                    r for r in rules if r["meter"] == a["meter"] and r.get("above") == a.get("above")
                    and {key_c(c) for c in r.get("when", [])} == union]):
                continue  # rules on exactly both sets of conditions decide where both hold, at every shared moment
            key = lambda r: tuple(str(r.get(k)) for k in ("price", "factor", "of", "of_units", "unpriced", "per", "minimum",
                                                          "increment", "list_price", "max_billable", "minimum_unknown", "precision"))
            if key(a) != key(b):
                errs.append(f"{where}: {a['meter']} has two rules that can both apply: {a.get('when')} / {b.get('when')}")


def registered_attr(name):
    """The registry attr a condition names: by its name, or a family (tool_options.*) by its prefix."""
    if name in REG["attrs"]:
        return REG["attrs"][name]
    for k, v in REG["attrs"].items():
        if k.endswith(".*") and k != "parameters.*" and name.startswith(k[:-1]) and len(name) > len(k) - 1:
            return v
    return None


def check_conditions(where, conds, ctx):
    """Every attribute is in the registry, its op fits the attribute's type, and its values are declared
    where the registry says (ctx maps those places to the values this file declares; a place the file
    cannot see, like a model's regions in a publisher's prices, is not checked)."""
    for c in conds:
        if "boundary" in c and (c["op"] not in (">", "<") or "number" not in c):
            errs.append(f"{where}: an unstated boundary needs op > or < against a number")
        if "number_max" in c and ("boundary" not in c or Decimal(c["number_max"]) <= Decimal(c["number"])):
            errs.append(f"{where}: number_max needs an unstated boundary and a value above number")
        if "window" in c and ctx.get("provider.time_windows") is not None and c["window"] not in ctx["provider.time_windows"]:
            errs.append(f"{where}: condition on unknown time window {c['window']}")
        for k in (c.get("time") or {}).get("except_calendars", []):
            if ctx.get("provider.calendars") is not None and k not in ctx["provider.calendars"]:
                errs.append(f"{where}: time window excepts unknown calendar {k}")
        if c["attr"].startswith("parameters."):
            name = c["attr"][len("parameters."):]
            params = ctx.get("model.parameters")
            if params is None:
                continue
            prm = params.get(name)
            if prm is None:
                errs.append(f"{where}: condition on unknown parameter {name}")
                continue
            kind = "string" if "values" in prm else "number" if ("min" in prm or "max" in prm) else None
            if kind and c["op"] not in OPS[kind]:
                errs.append(f"{where}: op {c['op']} does not fit parameter {name}")
            vals = {c["string"]} if "string" in c else set(c.get("strings", []))
            for n in vals - set(prm.get("values", vals)):
                errs.append(f"{where}: condition on unknown value {n} of parameter {name}")
            continue
        if "attr_value" in c:
            for name in (c["attr"], c["attr_value"]):
                other = registered_attr(name)
                if other is None or other["type"] != "number":
                    errs.append(f"{where}: attr_value condition on {name}, which is no number attr")
        a = registered_attr(c["attr"])
        if a is None:
            errs.append(f"{where}: condition on unknown attr {c['attr']}")
            continue
        if c["op"] not in OPS[a["type"]]:
            errs.append(f"{where}: op {c['op']} does not fit {a['type']} attr {c['attr']}")
        names = {c["string"]} if "string" in c else set(c.get("strings", []))
        known = ctx.get(a.get("values"))
        if a.get("values") and known is not None:
            for n in names - set(known):
                errs.append(f"{where}: condition on unknown {c['attr']} {n}")


def check_meters(where, prices):
    """Meters are in the registry; a factor's meter is priced and no factor chain loops."""
    if not prices:
        return
    rules = [dict(r, meter=m) for r in prices["rules"]
             for m in (r["meter"] if isinstance(r["meter"], list) else [r["meter"]])]
    named = [r["meter"] for r in rules] + [m for a in prices.get("adjustments", []) for m in a.get("meters", [])] \
        + [m for a in prices.get("allowances", []) for m in a.get("meters", [a.get("meter")]) if m] \
        + [a["meter"] for a in prices.get("caps", []) + prices.get("storage_billing", [])
           + prices.get("equivalents", []) if "meter" in a]
    for m in sorted(set(named)):
        if m not in REG["meters"]:
            errs.append(f"{where}: unknown meter {m}")
    for e in prices.get("equivalents", []):
        if "effective_from" in e and "effective_until" in e and span(e)[0] >= span(e)[1]:
            errs.append(f"{where}: equivalent {e['label']} ends before it starts")
    for r in rules:
        unit = (REG["meters"].get(r["meter"]) or {}).get("unit")
        if "per" in r and unit == "duration" and not isinstance(r["per"], str):
            errs.append(f"{where}: {r['meter']} per {r['per']}: a duration meter is priced per an ISO 8601 duration")
        if "per" in r and unit == "character" and isinstance(r["per"], str):
            errs.append(f"{where}: {r['meter']} per {r['per']}: a character meter is priced per a number")
        if "per" in r and unit == "concurrency" and not isinstance(r["per"], str):
            errs.append(f"{where}: {r['meter']} per {r['per']}: a concurrency meter is priced per an ISO 8601 duration (P1M)")
        if "precision" in r and unit != "duration":
            errs.append(f"{where}: {r['meter']} has a precision, which only a duration meter takes")
        if ("billed_at" in r or "billed_with" in r) and r["meter"] != "voices_created":
            errs.append(f"{where}: {r['meter']} says when it is billed (billed_at, billed_with), which only voices_created does")
        for dl in r.get("billed_with", []):
            if dl not in REG["dialects"]:
                errs.append(f"{where}: {r['meter']} billed with unknown dialect {dl}")
    priced = {r["meter"] for r in rules if "price" in r or "factor" in r or "of_units" in r}
    edges = {}
    for r in rules:
        if "of" in r:
            edges.setdefault(r["meter"], set()).add(r["of"])
            if r["of"] not in priced:
                errs.append(f"{where}: {r['meter']} is a factor of {r['of']}, which no rule prices")
            if r.get("above") is not None and not any(x["meter"] == r["of"] and x.get("above") == r["above"] for x in rules):
                errs.append(f"{where}: {r['meter']} above {r['above']} is a factor of {r['of']}, which has no such tier")
    def loops(m, seen):
        return any(n in seen or loops(n, seen | {n}) for n in edges.get(m, ()))
    for m in edges:
        if loops(m, {m}):
            errs.append(f"{where}: factor rules of {m} loop")


def check_names(where, label, items, key="name", anchors=False):
    """Names unique, at most one default, anchors strictly rising."""
    names = [x[key] for x in items or [] if isinstance(x, dict)]
    for n in sorted({n for n in names if names.count(n) > 1}):
        errs.append(f"{where}: {label} {n} twice")
    if sum(1 for x in items or [] if isinstance(x, dict) and x.get("default")) > 1:
        errs.append(f"{where}: {label} has more than one default")
    if anchors:
        order = ["minimal", "low", "medium", "high", "xhigh", "max"]
        seq = [order.index(x["anchor"]) for x in items or [] if "anchor" in x]
        if any(b <= a for a, b in zip(seq, seq[1:])):
            errs.append(f"{where}: {label} anchors do not rise strictly")


def check_thinking_off(where, th):
    """can_turn_off agrees with the modes and levels: thinks no needs true, false allows none; unsupported words are
    not listed ones."""
    if not th:
        return
    off = [x["name"] for x in th.get("modes", []) + th.get("levels", []) if x.get("thinks") == "no"]
    if off and th.get("can_turn_off") is not True:
        errs.append(f"{where}: {', '.join(off)} thinks no, so can_turn_off must be true")
    named = {x["name"] for x in th.get("modes", []) + th.get("levels", [])}
    for r in th.get("unsupported", []):
        if r["word"] in named and not r.get("endpoints") and not r.get("dialects"):
            errs.append(f"{where}: thinking word {r['word']} is both listed and unsupported")


def check_headerless_displays(where, m):
    """A thinking display with no wire value is turned on by a header alone: some constraint says which."""
    blocks = [m] + m.get("apis", []) + m.get("sites", []) + [y for x in m.get("sites", []) for y in x.get("apis", [])]
    headered = {c["target"] for b in blocks for c in b.get("constraints", []) if c["effect"] == "needs_header"}
    for b in blocks:
        for d in (b.get("thinking") or {}).get("display") or []:
            if d.get("wire_value") is False and f"thinking.display.{d['name']}" not in headered:
                errs.append(f"{where}: thinking display {d['name']} has no wire value but no needs_header constraint turns it on")


def check_capabilities(where, d, ctx=None):
    """The vocabularies and name rules of one model file or apis block."""
    th = d.get("thinking") or {}
    check_names(where, "mode", d.get("modes"))
    check_names(where, "thinking level", th.get("levels"), anchors=True)
    check_names(where, "thinking mode", th.get("modes"))
    check_names(where, "thinking display", th.get("display"))
    check_names(where, "cache lifetime", (d.get("cache") or {}).get("lifetimes"))
    check_names(where, "image detail level", (d.get("image") or {}).get("detail_levels"))
    if th.get("control") and th["control"] not in REG["controls"]:
        errs.append(f"{where}: unknown thinking control {th['control']}")
    for l in th.get("levels") or []:
        for al in l.get("aliases", []):
            for dl in al.get("dialects", []):
                if dl not in REG["dialects"]:
                    errs.append(f"{where}: level {l['name']} alias {al['word']} on unknown dialect {dl}")
            for e in al.get("endpoints", []):
                if ctx is not None and ctx.get("own.endpoints") is not None and e not in ctx["own.endpoints"]:
                    errs.append(f"{where}: level {l['name']} alias {al['word']} on unknown endpoint {e}")
    billed = (th.get("replay") or {}).get("billed_as")
    if billed and billed not in REG["meters"]:
        errs.append(f"{where}: replay billed as unknown meter {billed}")
    for md in d.get("modes") or []:
        for f in md.get("requires", []):
            if f not in REG["account_features"]:
                errs.append(f"{where}: mode {md['name']} requires unknown account feature {f}")
        fb = md.get("fallback_to")
        if fb and fb != "standard" and fb not in {x["name"] for x in d.get("modes") or []}:
            errs.append(f"{where}: mode {md['name']} falls back to unknown mode {fb}")
    check_media(where, d, ctx)
    tools = d.get("tools") or {}
    for side in ("server", "client"):
        check_names(where, f"{side} tool", tools.get(side))
        for b in tools.get(side) or []:
            if b["name"] not in REG["tools"]:
                errs.append(f"{where}: unknown tool {b['name']}")
            if b.get("results_billed_as") and b["results_billed_as"] not in REG["meters"]:
                errs.append(f"{where}: tool {b['name']} results billed as unknown meter {b['results_billed_as']}")
            for f in b.get("requires", []):
                if f not in REG["account_features"]:
                    errs.append(f"{where}: tool {b['name']} requires unknown account feature {f}")
            for o in b.get("option_limits", {}):
                if b.get("options") and o not in b["options"]:
                    errs.append(f"{where}: tool {b['name']} limits option {o}, which is not one of its options")
    for x in (d.get("cache") or {}).get("by_mode", []):
        for f in x.get("requires", []):
            if f not in REG["account_features"]:
                errs.append(f"{where}: cache mode {x['mode']} requires unknown account feature {f}")
    vd = d.get("video") or {}
    if any("when" in x for x in (vd.get("reference_video") or {}).get("encodings", [])):
        errs.append(f"{where}: a reference video encoding has conditions (only output encodings do)")


def check_media(where, d, ctx):
    """The audio, speech, transcription and embedding facts of one block. In an apis block or site listing (ctx's
    model.doc is the file's own facts) a voice or a dimension is checked against the block merged into the file."""
    base = (ctx or {}).get("model.doc")
    base = None if base is d else base
    au = d.get("audio") or {}
    for label, entries in (("audio input format", au.get("input_formats")), ("audio output format", au.get("output_formats"))):
        for x in entries or []:
            if not any(k in x for k in ("format", "container", "codec")):
                errs.append(f"{where}: {label} {x['value']} has neither a format nor a container or codec")
            if "format" in x and x["format"] not in REG["audio_formats"]:
                errs.append(f"{where}: {label} {x['value']} is unknown format {x['format']}")
            if "container" in x and x["container"] not in REG["audio_containers"]:
                errs.append(f"{where}: {label} {x['value']} has unknown container {x['container']}")
            if "codec" in x and x["codec"] not in REG["audio_codecs"]:
                errs.append(f"{where}: {label} {x['value']} has unknown codec {x['codec']}")
        values = [x["value"] for x in entries or []]
        for v in sorted({v for v in values if values.count(v) > 1}):
            errs.append(f"{where}: {label} {v} twice")
    for b in au.get("when", []):
        check_conditions(where, b["when"], ctx or {})
    methods = [x["method"] for x in (au.get("custom_voices") or {}).get("limits_by_method", [])]
    for x in sorted({x for x in methods if methods.count(x) > 1}):
        errs.append(f"{where}: custom voice limit for method {x} twice")
    va = merge((base or {}).get("audio"), au) if base else au
    voices, cv = set(va.get("voices", [])), va.get("custom_voices") or {}
    patterns = []
    for x in (au.get("custom_voices") or {}).get("id_patterns", []):
        try:
            re.compile(x)
        except re.error as e:
            errs.append(f"{where}: custom voice id pattern {x} does not compile: {e}")
    for x in cv.get("id_patterns", []):
        try:
            patterns.append(re.compile(x))
        except re.error:
            pass
    if au.get("no_preset_voices") and au.get("voices"):
        errs.append(f"{where}: no_preset_voices beside a list of voices")
    dv = va.get("default_voice")
    # presets counted but not named: a default voice that is no custom id can be any of them
    unnamed = "preset_voice_count" in va and not voices
    if dv and {"default_voice", "voices", "custom_voices"} & set(au) and dv not in voices \
            and not any(p.search(dv) for p in patterns) and not unnamed:
        errs.append(f"{where}: default voice {dv} is neither one of its voices nor matched by a custom voice id pattern")
    if {"voice_languages", "voices"} & set(au):
        for v in va.get("voice_languages", {}):
            if v not in voices:
                errs.append(f"{where}: voice languages for {v}, which is not one of its voices")
    sp = d.get("speech") or {}
    for b in [sp] + sp.get("when", []):
        scripts = [w["script"] for w in (b.get("billed_characters") or {}).get("weights", [])]
        for x in scripts:
            if x not in ISO15924:
                errs.append(f"{where}: billed character weight for {x}, which is not an ISO 15924 script code")
        for x in sorted({x for x in scripts if scripts.count(x) > 1}):
            errs.append(f"{where}: billed character weight for {x} twice")
    for b in sp.get("when", []) + (d.get("transcription") or {}).get("when", []):
        check_conditions(where, b["when"], ctx or {})
    tr = d.get("transcription") or {}
    vt = merge((base or {}).get("transcription"), tr) if base else tr
    for b in [vt] + vt.get("when", []):
        kw = b.get("keywords") or {}
        rng = kw.get("weights") or {}
        extras = [Decimal(x["value"]) for x in kw.get("extra_weights", [])]
        for x in extras:
            if ("min" not in rng or Decimal(rng["min"]) <= x) and ("max" not in rng or x <= Decimal(rng["max"])) and rng:
                errs.append(f"{where}: keyword extra weight {x} is inside the weights range")
        for x in sorted({x for x in extras if extras.count(x) > 1}):
            errs.append(f"{where}: keyword extra weight {x} twice")
    em = d.get("embedding") or {}
    if em:
        for k in em.get("as_published", {}):
            if k in em:
                errs.append(f"{where}: embedding.{k} both as a count and as published")
        ve = merge((base or {}).get("embedding"), em) if base else em
        dims, rng = ve.get("dimensions"), ve.get("dimensions_range")
        if dims and rng:
            errs.append(f"{where}: embedding dimensions both as a list and as a range")
        if dims and "default" in dims and dims["default"] not in dims["values"]:
            errs.append(f"{where}: embedding dimensions default {dims['default']} is not one of its values")
        for x in ve.get("recommended_dimensions", []):
            if dims and x not in dims["values"] or rng and not (
                    ("min" not in rng or Decimal(rng["min"]) <= x) and ("max" not in rng or x <= Decimal(rng["max"]))):
                errs.append(f"{where}: recommended embedding dimensions {x} outside its dimensions")
        words = [x["word"] for x in ve.get("purposes", [])]
        for w in sorted({w for w in words if words.count(w) > 1}):
            errs.append(f"{where}: embedding purpose {w} twice")
        for x in ve.get("purpose_prefixes", []):
            if x["word"] not in words and x["word"] not in REG["embedding_purposes"]:
                errs.append(f"{where}: purpose prefix for {x['word']}, which is neither one of its purposes nor a registry purpose")


def chat_audio(m, dialect, side):
    """A chat dialect's view of the model takes (side input) or gives (side output) audio."""
    mods = m.get("modalities")
    for a in m.get("apis", []):
        if a["dialect"] == dialect and a.get("modalities"):
            mods = merge(mods, a["modalities"])
    return "audio" in (mods or {}).get(side, [])


def check_kinds(where, m, dialects):
    """Tasks and blocks agree with the kinds of the dialects that serve them: a speech, transcription or embedding
    task is served by a dialect of its kind, or (speech) a chat dialect with audio in or out; a speech,
    transcription or embedding block is only where such a dialect serves the model."""
    serves = {"speech": lambda d: KIND.get(d) == "speech" or KIND.get(d) == "chat" and chat_audio(m, d, "output"),
              "transcription": lambda d: KIND.get(d) == "transcriptions" or KIND.get(d) == "chat" and chat_audio(m, d, "input"),
              "embedding": lambda d: KIND.get(d) == "embeddings"}
    tasks = set(m.get("tasks", []))
    if tasks & set(TASK_KINDS):
        for d in dialects:
            k = KIND.get(d)
            if k not in GENERATION_KINDS:
                continue
            if any(k == TASK_KINDS[t] or k == "chat" and t != "embedding" and chat_audio(
                    m, d, "output" if t == "text_to_speech" else "input") for t in tasks & set(TASK_KINDS)):
                continue
            if k == "chat" and "chat" in tasks or k in ("images", "image_prompts") and tasks & {
                    "image_generation", "image_edit", "layer_decomposition"} or k == "videos" and tasks & {"video_generation", "video_edit"}:
                continue
            errs.append(f"{where}: dialect {d} ({k}) serves none of its tasks {', '.join(sorted(tasks))}")
    blocks = [(None, m)] + [(a["dialect"], a) for a in m.get("apis", [])] + [(None, x) for x in m.get("sites", [])] \
        + [(a["dialect"], a) for x in m.get("sites", []) for a in x.get("apis", [])]
    for dl, b in blocks:
        ds = [dl] if dl else dialects
        for blk, ok in serves.items():
            if blk in b and ds and not any(ok(d) for d in ds):
                errs.append(f"{where}: {'an' if blk[0] in 'aeiou' else 'a'} {blk} block, but no dialect that serves it" + (f" ({dl})" if dl else ""))


def check_constraints(where, cs, ctx):
    for c in cs or []:
        for path in [c["target"]] + ([c["with"]] if "with" in c else []):
            head, _, rest = path.partition(".")
            if head == "modes":
                if rest not in ctx.get("modes", set()):
                    errs.append(f"{where}: constraint on unknown mode {rest}")
            elif head == "parameters" and rest:
                if ctx.get("model.parameters") is not None and rest not in ctx["model.parameters"]:
                    errs.append(f"{where}: constraint on unknown parameter {rest}")
            elif head == "text_modes" and rest:
                if rest not in ctx.get("model.text_modes", []):
                    errs.append(f"{where}: constraint on unknown text mode {rest}")
            elif head == "regions" and rest:
                if rest not in ctx.get("model.regions", []):
                    errs.append(f"{where}: constraint on unknown region {rest}")
            elif head == "request_content":
                role, _, modality = rest.partition(".")
                if not (rest == "text" or role in REG["media_roles"] and modality in ("", "image", "video", "audio")):
                    errs.append(f"{where}: constraint on unknown request content {rest}")
            elif path.startswith("structured_output.keyword_classes."):
                if path.split(".", 2)[2] not in REG["keyword_classes"]:
                    errs.append(f"{where}: constraint on unknown keyword class {path.split('.', 2)[2]}")
            elif not path_ok(path):
                errs.append(f"{where}: constraint target {path} is not a model field")
        if "min" in c and "max" in c and Decimal(c["min"]) > Decimal(c["max"]):
            errs.append(f"{where}: constraint min > max")
        check_conditions(where, c.get("when", []), ctx)


def check_access(where, acs, prov, ctx=None):
    """access_conditions: any_of groups; the packs pack conditions name are the provider's; their conditions."""
    packs = {x["key"]: x["kind"] for x in prov.get("packs", [])}
    for a in acs or []:
        for c in a.get("any_of", [a]):
            check_conditions(where, c.get("when", []), ctx if ctx is not None else pctx.get(prov["key"], {}))
            for k in c.get("packs", []):
                if k not in packs:
                    errs.append(f"{where}: access condition names unknown pack {k}")
                elif packs[k] != c["kind"].removesuffix("_at_least"):
                    errs.append(f"{where}: {c['kind']} names pack {k} of kind {packs[k]}")


# ---------------------------------------------------------------- price books

def check_books(where, books, ctx, prov):
    """Books are unique per site and currency, name declared sites, and name one wherever the provider has several.
    A price condition may name any region of the book's site (every site's, for a book of no site): a printed price
    cell is a fact even where the model's own regions do not list the region, which still say where it is served."""
    sites = [s["key"] for s in prov.get("sites", [])]
    seen = set()
    for b in books or []:
        if "model.regions" in ctx and sites:
            regions = site_regions.get((prov["key"], b["site"]), set()) if "site" in b else \
                set().union(*[site_regions.get((prov["key"], x), set()) for x in sites])
            ctx = dict(ctx, **{"model.regions": sorted(regions)})
        if "site" in b and b["site"] not in sites:
            errs.append(f"{where}: prices for unknown site {b['site']}")
        if "site" not in b and len(sites) > 1:
            errs.append(f"{where}: prices name no site though {prov['key']} has several")
        k = (b.get("site"), b["currency"])
        if k in seen:
            errs.append(f"{where}: two price books for site {k[0]} in {k[1]}")
        seen.add(k)
        b = dict(b, rules=b.get("rules", []) + expand_tables(where, b.get("tables", [])))
        check_prices(where, b, ctx)
        check_meters(where, b)


def check_tariffs(where, books, owner):
    """Tariff semantics of the books' rules (tables expanded): applies_per channel only where owner (the model
    or service the books price; None for a provider's own books) states transcription.channels.billed each;
    max_billable_per wherever applies_per and max_billable both are; minimum, increment and max_billable of a
    duration meter written as ISO 8601 durations."""
    each = ((owner or {}).get("transcription") or {}).get("channels", {}).get("billed") == "each"
    for b in books or []:
        n = len(errs)
        rules = b.get("rules", []) + expand_tables(where, b.get("tables", []))
        del errs[n:]  # malformed tables are check_books' to report
        for r in rules:
            for m in r["meter"] if isinstance(r["meter"], list) else [r["meter"]]:
                if r.get("applies_per") == "channel" and not each:
                    errs.append(f"{where}: {m} applies per channel, but transcription.channels.billed is not each")
                if "applies_per" in r and "max_billable" in r and "max_billable_per" not in r:
                    errs.append(f"{where}: {m} applies per channel with max_billable but no max_billable_per")
                if (REG["meters"].get(m) or {}).get("unit") == "duration":
                    for k in ("minimum", "increment", "max_billable"):
                        if k in r and not str(r[k]).startswith("P"):
                            errs.append(f"{where}: {m} {k} {r[k]} is not an ISO 8601 duration")


def key_condition(attr, v):
    """A table row's key value as conditions: a string is `is`, an array of strings `in`, an object any other op, an
    array of objects conditions that all hold."""
    if isinstance(v, str):
        return {"attr": attr, "op": "is", "string": v}
    if isinstance(v, list) and v and isinstance(v[0], dict):
        return [dict({"attr": attr}, **x) for x in v]  # conditions that all hold
    if isinstance(v, list):
        return {"attr": attr, "op": "in", "strings": v} if len(v) > 1 else {"attr": attr, "op": "is", "string": v[0]}
    return dict({"attr": attr}, **v)


def expand_tables(where, tables):
    """The rules price tables stand for (schema $defs.priceTable): one per row and column."""
    rules = []
    for t in tables:
        for r in t["rows"]:
            if len(r["cells"]) != len(t["columns"]):
                errs.append(f"{where}: a price table row has {len(r['cells'])} cells for {len(t['columns'])} columns")
                continue
            if set(r) - {"cells"} != set(t["keys"]):
                errs.append(f"{where}: a price table row keys {sorted(set(r) - {'cells'})}, not {t['keys']}")
                continue
            keys = []
            for k in t["keys"]:
                if r[k] is not None:
                    kc = key_condition(k, r[k])
                    keys += kc if isinstance(kc, list) else [kc]
            for c, cell in zip(t["columns"], r["cells"]):
                rule = {k: c[k] for k in ("meter", "per", "above", "minimum", "increment", "precision") if k in c}
                rule.update({k: t[k] for k in ("effective_from", "effective_until", "time_zone") if k in t})
                rule.update({k: c[k] for k in ("promotional", "max_billable", "applies_per", "max_billable_per", "note") if k in c})
                if cell is None:
                    rule["unpriced"] = True
                    rule.pop("minimum", None)
                    rule.pop("increment", None)
                    rule.pop("precision", None)
                elif isinstance(cell, dict):
                    rule.update(cell)
                else:
                    rule["price"] = cell
                when = t.get("when", []) + c.get("when", []) + keys
                if when:
                    rule["when"] = when
                rules.append(rule)
    return rules


# ---------------------------------------------------------------- merged views

MODEL_FIELDS = SCHEMAS["offer"]["$defs"]["modelFields"]["enum"]


def merge(base, over):
    if isinstance(base, dict) and isinstance(over, dict):
        out = dict(base)
        for k, v in over.items():
            out[k] = merge(out.get(k), v)
        return out
    return over


def drop(doc, path):
    head, _, rest = path.partition(".")
    if not rest:
        doc.pop(head, None)
    elif isinstance(doc.get(head), dict):
        drop(doc[head], rest)


OFFER_ONLY = ("model", "ids", "unknown", "$schema", "same_weights_as", "recommended")


def view(model, offer):
    """The merged view of an offer (schema/offer.schema.json): the model file's model facts, the offer's fields,
    the offer's unknown paths removed."""
    doc = {k: json.loads(json.dumps(v)) for k, v in model.items() if k in MODEL_FIELDS}
    for k, v in offer.items():
        if k in OFFER_ONLY:
            continue
        doc[k] = merge(doc.get(k), v)
    for p in offer.get("unknown", []):
        drop(doc, p)
    return doc


# ---------------------------------------------------------------- providers

def check_model_list(sw, s, e):
    """An endpoint's model_list: only where the endpoint serves no models dialect itself; a dialect of kind models served
    by the endpoint it names (or, without one, by some endpoint of the site); a url's placeholders those of the endpoint."""
    ml = e.get("model_list")
    if ml is None:
        return
    where = f"{sw}: endpoint {e.get('key') or e['base_url']} model_list"
    if any(REG["dialects"].get(d, {}).get("kind") == "models" for d in e["dialects"]):
        errs.append(f"{where}: the endpoint serves a models dialect itself")
    if "dialect" in ml:
        dl = ml["dialect"]
        if REG["dialects"].get(dl, {}).get("kind") != "models":
            errs.append(f"{where}: {dl} is not a dialect of kind models")
        if "endpoint" in ml:
            target = [x for x in s["endpoints"] if x.get("key") == ml["endpoint"]]
            if not target:
                errs.append(f"{where}: unknown endpoint {ml['endpoint']}")
            elif dl not in target[0]["dialects"]:
                errs.append(f"{where}: endpoint {ml['endpoint']} does not serve {dl}")
        elif not any(dl in x["dialects"] for x in s["endpoints"]):
            errs.append(f"{where}: no endpoint of the site serves {dl}")
    if "url" in ml:
        names = {v["name"] for v in e.get("variables", [])}
        for ph in re.findall(r"\{([^}]*)\}", ml["url"]):
            if ph == "region" and not e.get("regions"):
                errs.append(f"{where}: url has {{region}} but the endpoint has no regions")
            elif ph != "region" and ph not in names:
                errs.append(f"{where}: url has {{{ph}}}, which is not one of the endpoint's variables")


providers = {}
for f in sorted(glob.glob(os.path.join(cat, "*/provider.json"))):
    p = json.load(open(f))
    if p["key"] != f.split(os.sep)[-2]:
        errs.append(f"{rel(f)}: key {p['key']} is not the provider's directory, {f.split(os.sep)[-2]}")
    providers[p["key"]] = p
for d in sorted(glob.glob(os.path.join(cat, "*"))):
    if os.path.isdir(d) and not os.path.exists(os.path.join(d, "provider.json")):
        errs.append(f"{rel(d)}: directory without provider.json")

for d, types in REG["tool_types"].items():
    if d not in REG["dialects"]:
        errs.append(f"registry.json: tool types of unknown dialect {d}")
    for typ, x in types.items():
        if x["tool"] not in REG["tools"]:
            errs.append(f"registry.json: tool type {d} {typ} is unknown tool {x['tool']}")

for name, c in REG["controls"].items():
    for x in c["fields"]:
        if x["dialect"] not in REG["dialects"]:
            errs.append(f"registry.json: control {name} names unknown dialect {x['dialect']}")

for name, x in REG["dialects"].items():
    base = x.get("siblings_of")
    if base is not None and base not in REG["dialects"]:
        errs.append(f"registry.json: dialect {name} is a sibling of unknown dialect {base}")
    elif base is not None and (base == name or "siblings_of" in REG["dialects"][base]):
        errs.append(f"registry.json: dialect {name} is a sibling of {base}, which is itself a sibling")
    words = [v["word"] for v in x.get("embedding_purpose_values", [])]
    for w in words:
        if w not in REG["embedding_purposes"]:
            errs.append(f"registry.json: dialect {name} gives a value to unknown embedding purpose {w}")
    for w in sorted({w for w in words if words.count(w) > 1}):
        errs.append(f"registry.json: dialect {name} gives embedding purpose {w} two values")
    fields = [f["field"] for f in x.get("field_defaults", [])]
    for f in sorted({f for f in fields if fields.count(f) > 1}):
        errs.append(f"registry.json: dialect {name} has two defaults for {f}")
    pub = providers.get(x.get("publisher"))
    if "base_path" in x and pub is not None and any(name in e["dialects"] for st in pub.get("sites", []) for e in st["endpoints"]):
        errs.append(f"registry.json: dialect {name} has a base_path though its publisher's endpoints show its base")

for name, x in REG["audio_formats"].items():
    if "container" in x and x["container"] not in REG["audio_containers"]:
        errs.append(f"registry.json: audio format {name} has unknown container {x['container']}")
    if "codec" in x and x["codec"] not in REG["audio_codecs"]:
        errs.append(f"registry.json: audio format {name} has unknown codec {x['codec']}")

pctx, site_regions, site_dialects, site_scopes, site_eps = {}, {}, {}, {}, {}
for k, p in providers.items():
    where = f"{k}/provider.json"
    sites = p.get("sites", [])
    pctx[k] = {"provider.billing_tiers": [x["name"] for x in p.get("billing_tiers", [])],
               "provider.container_memory": (p.get("container_memory") or {}).get("values", []),
               "provider.api_versions": [x["name"] for x in p.get("api_versions", [])],
               "provider.sites": [s["key"] for s in sites],
               "provider.endpoints": [e["key"] for s in sites for e in s["endpoints"] if "key" in e],
               "provider.scopes": [x["key"] for s in sites for x in s.get("scopes", [])],
               "provider.key_kinds": [x["key"] for s in sites for x in s.get("key_kinds", [])],
               "provider.time_windows": list(p.get("time_windows", {})),
               "provider.calendars": [x["key"] for x in p.get("calendars", [])],
               "registry.account_features": list(REG["account_features"]),
               "registry.request_features": list(REG["request_features"]),
               "registry.outcomes": list(REG["outcomes"]),
               "registry.voice_kinds": list(REG.get("voice_kinds", {}))}
    check_names(where, "api version", p.get("api_versions"))
    check_names(where, "billing tier", p.get("billing_tiers"))
    check_names(where, "site", sites, key="key")
    check_names(where, "fee", p.get("fees"))
    for f in p.get("fees", []):
        for pm in f.get("except_payment_methods", []):
            if not any(g["on"] == f["on"] and pm in g.get("payment_methods", []) for g in p["fees"]):
                errs.append(f"{where}: fee {f['name']} excepts {pm}, but no {f['on']} fee names it")
    check_names(where, "calendar", p.get("calendars"), key="key")
    check_names(where, "pack", p.get("packs"), key="key")
    check_names(where, "service", p.get("services"), key="key")
    check_names(where, "operator", p.get("operators"), key="key")
    for x in p.get("operators", []):
        if x["key"] in providers:
            errs.append(f"{where}: operator {x['key']} has a provider file; name the provider instead")
    for name, w in p.get("time_windows", {}).items():
        for c in w.get("except_calendars", []):
            if c not in pctx[k]["provider.calendars"]:
                errs.append(f"{where}: time window {name} excepts unknown calendar {c}")
    for s in sites:
        sw = f"{where} site {s['key']}"
        regions = s.get("regions", [])
        site_regions[(k, s["key"])] = set(regions)
        site_dialects[(k, s["key"])] = {}
        site_scopes[(k, s["key"])] = {x["key"] for x in s.get("scopes", [])}
        site_eps[(k, s["key"])] = {e["key"] for e in s["endpoints"] if "key" in e}
        check_names(sw, "endpoint", [e for e in s["endpoints"] if "key" in e], key="key")
        check_names(sw, "scope", s.get("scopes"), key="key")
        check_names(sw, "key kind", s.get("key_kinds"), key="key")
        check_names(sw, "plan", s.get("plans"), key="key")
        for x in s.get("scopes", []):
            for r in x["regions"]:
                if r not in regions:
                    errs.append(f"{sw}: scope {x['key']} names unknown region {r}")
        for x in s.get("deployment_ids", []):
            try:
                re.compile(x["pattern"])
            except re.error as e:
                errs.append(f"{sw}: deployment id pattern does not compile: {e}")
        for pl in s.get("plans", []):
            for e in pl.get("endpoints", []):
                if e not in site_eps[(k, s["key"])]:
                    errs.append(f"{sw}: plan {pl['key']} names unknown endpoint {e}")
        for e in s["endpoints"]:
            if e.get("bills") == "plan" and not any(
                    e.get("key") in pl.get("endpoints", []) for pl in s.get("plans", [])):
                errs.append(f"{sw}: endpoint {e.get('key') or e['base_url']} bills plans, but no plan of the site lists it")
            for dl in e["dialects"]:
                if dl not in REG["dialects"]:
                    errs.append(f"{sw}: unknown dialect {dl}")
                elif REG["dialects"][dl].get("siblings_of", dl) not in e["dialects"]:
                    errs.append(f"{sw}: endpoint {e['base_url']} serves {dl} but not {REG['dialects'][dl]['siblings_of']}, whose sibling it is")
                site_dialects[(k, s["key"])].setdefault(dl, []).append(e)
            for r in e.get("regions", []):
                if r not in regions:
                    errs.append(f"{sw}: endpoint {e['base_url']} names unknown region {r}")
            if "{region}" in e["base_url"] and not e.get("regions"):
                errs.append(f"{sw}: endpoint {e['base_url']} has {{region}} but no regions")
            names = {v["name"] for v in e.get("variables", [])}
            for ph in re.findall(r"\{([^}]*)\}", e["base_url"]):
                if ph != "region" and ph not in names:
                    errs.append(f"{sw}: endpoint {e['base_url']} has {{{ph}}}, which is not one of its variables")
            for n in names:
                if "{" + n + "}" not in e["base_url"]:
                    errs.append(f"{sw}: endpoint {e['base_url']} declares variable {n} it does not use")
    check_books(where, p.get("prices"), pctx[k], p)
    check_tariffs(where, p.get("prices"), None)
    for x in p.get("packs", []):
        for mt in x.get("meters", []):
            if mt not in REG["meters"]:
                errs.append(f"{where}: pack {x['key']} draws unknown meter {mt}")
        if "site" in x and x["site"] not in pctx[k]["provider.sites"]:
            errs.append(f"{where}: pack {x['key']} for unknown site {x['site']}")
        for d in x.get("draw", []):
            check_conditions(f"{where} pack {x['key']}", d.get("when", []), pctx[k])
        if "max_purchase" in x and x["max_purchase"] < x.get("min_purchase", 1):
            errs.append(f"{where}: pack {x['key']} max_purchase {x['max_purchase']} below its min_purchase")
        whens = [json.dumps(d.get("when", []), sort_keys=True) for d in x.get("draw", [])]
        if len(set(whens)) != len(whens):
            errs.append(f"{where}: pack {x['key']} has two draw ratios with the same conditions")
    for s in sites:
        sw = f"{where} site {s['key']}"
        for x in s.get("region_features", []):
            for r in x["regions"]:
                if r not in s.get("regions", []):
                    errs.append(f"{sw}: feature {x['feature']} names unknown region {r}")
        for e in s["endpoints"]:
            for b in e.get("dialect_behavior", []):
                if b["dialect"] not in e["dialects"]:
                    errs.append(f"{sw}: endpoint {e['base_url']} behaviour for {b['dialect']}, which it does not serve")
                if "verifies_credentials" in b and REG["dialects"].get(b["dialect"], {}).get("kind") != "models":
                    errs.append(f"{sw}: endpoint {e['key']} says whether {b['dialect']} verifies credentials, which only a model list (a dialect of kind models) does")
                fields = [f["field"] for f in b.get("field_defaults", [])]
                for f in sorted({f for f in fields if fields.count(f) > 1}):
                    errs.append(f"{sw}: endpoint {e['base_url']} has two {b['dialect']} defaults for {f}")
            for mp in e.get("id_mapping", []):
                check_conditions(sw, mp.get("when", []), pctx[k])
            check_model_list(sw, s, e)
            if "purpose" in e and e["purpose"]["kind"] not in REG.get("endpoint_purposes", {}):
                errs.append(f"{sw}: endpoint {e.get('key') or e['base_url']} has unknown purpose kind {e['purpose']['kind']}")
            seen_headers = set()
            for h in e.get("required_headers", []):
                for dl in h["dialects"]:
                    if dl not in e["dialects"]:
                        errs.append(f"{sw}: endpoint {e['base_url']} requires header {h['name']} for {dl}, which it does not serve")
                    if (h["name"].lower(), dl) in seen_headers:
                        errs.append(f"{sw}: endpoint {e['base_url']} requires header {h['name']} twice for {dl}")
                    seen_headers.add((h["name"].lower(), dl))
        for kk in s.get("key_kinds", []):
            for b in kk.get("billing", []):
                check_conditions(sw, b.get("when", []), pctx[k])
                for e in b.get("endpoints", []):
                    if e not in site_eps[(k, s["key"])]:
                        errs.append(f"{sw}: key kind {kk['key']} billing names unknown endpoint {e}")
        for pl in s.get("plans", []):
            cr = pl.get("credit_rule") or {}
            for x in cr.get("multipliers", []):
                if x["meter"] not in REG["meters"]:
                    errs.append(f"{sw}: plan {pl['key']} credit multiplier on unknown meter {x['meter']}")
            for x in cr.get("rates", []):
                check_conditions(sw, x["when"], pctx[k])
        check_access(f"{where} site {s['key']}", s.get("access_conditions"), p)
        for e in s["endpoints"]:
            for a in e.get("auth") or s["auth"]:
                for dl in a.get("dialects", []):
                    if dl not in e["dialects"] and e.get("auth"):
                        errs.append(f"{where} site {s['key']}: endpoint {e['base_url']} auth {a['kind']} names {dl}, which it does not serve")
        for a in s["auth"]:
            for dl in a.get("dialects", []):
                if not any(dl in e["dialects"] for e in s["endpoints"] if not e.get("auth")):
                    errs.append(f"{where} site {s['key']}: auth {a['kind']} names {dl}, which no endpoint taking the site's auth serves")
        for a in s["auth"] + [a for e in s["endpoints"] for a in e.get("auth", [])]:
            if a.get("deployment_ids_only") and "deployment_ids" not in s:
                errs.append(f"{where} site {s['key']}: auth {a['kind']} takes only deployment ids, but the site has no deployment_ids")
        for x in p.get("packs", []):
            if "key_kind" in x and x.get("site", s["key"]) == s["key"] and x["key_kind"] not in {y["key"] for y in s.get("key_kinds", [])} \
                    and not any(x["key_kind"] in {y["key"] for y in t.get("key_kinds", [])} for t in sites):
                errs.append(f"{where}: pack {x['key']} names unknown key kind {x['key_kind']}")
    if glob.glob(os.path.join(cat, k, "models", "*.json")) and not p.get("families"):
        errs.append(f"{where}: models but no families")
    if glob.glob(os.path.join(cat, k, "offers", "*", "*.json")) and not sites:
        errs.append(f"{where}: offers but no sites")
    for f in glob.glob(os.path.join(cat, k, "*")):
        if os.path.basename(f) not in ("provider.json", "models", "offers", "sources.json"):
            errs.append(f"{rel(f)}: unexpected file")


def served_sites(m, prov):
    """The provider's sites that serve a model, offer or service (its site listings; absent: every site)."""
    sites = [s["key"] for s in prov.get("sites", [])]
    if "sites" not in m:
        return sites
    return [s for s in sites if s in {x["site"] for x in m["sites"]}]


def check_serving(where, m, prov):
    """The sites, dialects, regions and scopes of a model, offer or service are ones the provider's sites declare."""
    pk, sites = prov["key"], [s["key"] for s in prov.get("sites", [])]
    for x in m.get("sites", []):
        s = x["site"]
        if "models" in x and "kind" not in m:
            errs.append(f"{where}: site {s} listing names models, which only a service's listing does")
        if s not in sites:
            errs.append(f"{where}: unknown site {s}")
            continue
        for r in x.get("regions", []):
            if r not in site_regions[(pk, s)]:
                errs.append(f"{where}: site {s} lists region {r} it does not have")
        for c in x.get("scopes", []):
            if c not in site_scopes[(pk, s)]:
                errs.append(f"{where}: site {s} lists scope {c} it does not have")
    mine = served_sites(m, prov)
    if "sites" in m and not mine:
        for x in ("dialects", "prices", "modes", "regions", "apis", "inference_geos", "scopes"):
            if x in m:
                errs.append(f"{where}: {x} though none of {pk}'s sites serves it")
        return
    for dl in m.get("dialects", []) + ([m["dialect"]] if "dialect" in m else []):
        if dl not in REG["dialects"]:
            errs.append(f"{where}: unknown dialect {dl}")
        elif not any(dl in site_dialects[(pk, s)] for s in mine):
            errs.append(f"{where}: no endpoint of {pk} serves {dl}")
    regions = set().union(*[site_regions[(pk, s)] for s in mine]) if mine else set()
    for r in m.get("regions", []):
        if r not in regions:
            errs.append(f"{where}: region {r} is not a region of its sites")
    for s in {x["site"] for x in m.get("sites", [])}:
        ls = [x for x in m["sites"] if x["site"] == s]
        seen = set()
        for x in ls:
            for r in x.get("regions", []):
                if m.get("regions") and r not in m["regions"]:
                    errs.append(f"{where}: site {s} lists region {r}, which is not in its regions")
            for e in x.get("endpoints", []):
                if e not in site_eps[(pk, s)]:
                    errs.append(f"{where}: site {s} lists endpoint {e} it does not have")
            for t in {(r, c, e) for r in x.get("regions", ["*"]) for c in x.get("scopes", ["*"]) for e in x.get("endpoints", ["*"])}:
                if t in seen:
                    errs.append(f"{where}: site {s} has two listings for region {t[0]}, scope {t[1]}, endpoint {t[2]}")
                seen.add(t)
    scopes = set().union(*[site_scopes[(pk, s)] for s in mine]) if mine else set()
    for c in m.get("scopes", []):
        if c not in scopes:
            errs.append(f"{where}: scope {c} is not a scope of its sites")
    eps = set().union(*[site_eps[(pk, s)] for s in mine]) if mine else set()
    for e in m.get("endpoints", []):
        if e not in eps:
            errs.append(f"{where}: unknown endpoint {e}")


# ---------------------------------------------------------------- models and offers

models, ids, cond_legacy = {}, {}, {}
for k, p in providers.items():
    for f in sorted(glob.glob(os.path.join(cat, k, "models", "*.json"))):
        m = json.load(open(f))
        models[m["id"]] = (f, m, p)
        if os.path.basename(f) != slug(m["id"]) + ".json":
            errs.append(f"{rel(f)}: file name is not the slug of {m['id']}")
        site_ids = [i["id"] for x in m.get("sites", []) for i in x.get("ids", []) if i["id"] != m["id"]]
        for i in [m["id"]] + alias_ids(m) + [x["id"] for x in m.get("legacy_ids", []) if "when" not in x] + sorted(set(site_ids)):
            if i in ids:
                errs.append(f"{rel(f)}: id {i} also names {ids[i]}")
            ids[i] = m["id"]
        for x in m.get("legacy_ids", []):
            if "when" in x:
                if x["id"] in cond_legacy:
                    errs.append(f"{rel(f)}: conditional legacy id {x['id']} also names {cond_legacy[x['id']]}")
                cond_legacy[x["id"]] = m["id"]

offers = []
platform_ids = {k: {i for mid, (f, m, p) in models.items() if p["key"] == k for i in [mid] + alias_ids(m)
                    + [x["id"] for s in m.get("sites", []) for x in s.get("ids", [])]} for k in providers}
for k, p in providers.items():
    taken = {}
    for f in sorted(glob.glob(os.path.join(cat, k, "offers", "*", "*.json"))):
        o = json.load(open(f))
        where = rel(f)
        pub = o["model"]["publisher"] if "model" in o else "_"
        if f.split(os.sep)[-2] != pub:
            errs.append(f"{where}: not in the directory {pub} (the publisher of its model, or _ for an offer naming none)")
        if os.path.basename(f) != slug(o["ids"][0]["id"]) + ".json":
            errs.append(f"{where}: file name is not the slug of its first id {o['ids'][0]['id']}")
        if pub == k:
            errs.append(f"{where}: a provider's own model is a model file, not an offer")
        if o.get("operator") == k:
            errs.append(f"{where}: operator is the platform itself (leave it out)")
        elif "operator" in o and o["operator"] not in providers and o["operator"] not in {x["key"] for x in p.get("operators", [])}:
            errs.append(f"{where}: operator {o['operator']} is neither a provider nor one of {k}'s operators")
        target = None
        if "model" in o:
            mid = o["model"]["id"]
            target = models.get(mid)
            if target is None or target[2]["key"] != pub:
                errs.append(f"{where}: no model {pub}/{mid} in the catalog")
                continue
        for x in o["ids"]:
            if x["id"] in taken and taken[x["id"]] != f:
                errs.append(f"{where}: id {x['id']} also names {rel(taken[x['id']])}")
            taken[x["id"]] = f
            platform_ids[k].add(x["id"])
        offers.append((f, o, p, target))


def targets(prov, offer):
    """The ids a migration or fallback-credit target may name: in a model file, catalog ids; in an offer, the ids the
    platform serves (its offers' ids and its own models' ids)."""
    if offer is None:
        return set(ids)
    return platform_ids[prov["key"]]


def check_migration(where, mg, ctx, prov, offer=None):
    if not mg:
        return
    known, unlisted = targets(prov, offer), set(mg.get("uncatalogued", []))
    for x in mg.get("suggested", []) + [s["to"] for s in mg.get("automatic", []) if "to" in s]:
        if x not in known and x not in unlisted:
            errs.append(f"{where}: migration names {x}, which is not " + ("in the catalog" if offer is None else f"an id {prov['key']} serves") + " (list it in uncatalogued)")
    for x in unlisted:
        if x in known:
            errs.append(f"{where}: migration lists {x} as uncatalogued, but the catalog has it")
        if x not in mg.get("suggested", []) + [s.get("to") for s in mg.get("automatic", [])]:
            errs.append(f"{where}: migration lists {x} as uncatalogued, but names it nowhere")
    for s in mg.get("automatic", []):
        check_conditions(where, s.get("when", []), ctx)
    whens = [json.dumps(s.get("when", []), sort_keys=True) for s in mg.get("automatic", [])]
    if len(set(whens)) != len(whens):
        errs.append(f"{where}: migration has two automatic steps with the same conditions")


def check_fallback_credit(where, fc, prov, offer=None):
    if not fc:
        return
    known = targets(prov, offer)
    for x in fc.get("redeemable_on", []):
        if x not in known:
            errs.append(f"{where}: fallback credit redeemable on {x}, which is not " + ("in the catalog" if offer is None else f"an id {prov['key']} serves"))
    eps = {e["key"] for s in prov.get("sites", []) for e in s["endpoints"] if "key" in e}
    for e in fc.get("endpoints", []):
        if e not in eps:
            errs.append(f"{where}: fallback credit names unknown endpoint {e}")


def check_tool_types(where, m):
    """Every built-in tool type the model lists, as each of its dialects sees it, is in the registry's tool_types for
    that dialect with the same tool and, where the registry fixes it, the same side."""
    for d in m.get("dialects", []):
        tools = m.get("tools") or {}
        for a in m.get("apis", []):
            if a["dialect"] == d and "tools" in a:
                tools = merge(tools, a["tools"])
        known = REG["tool_types"].get(d, {})
        for side in ("server", "client"):
            for b in tools.get(side) or []:
                for typ in b.get("types", []):
                    x = known.get(typ)
                    if x is None:
                        errs.append(f"{where}: tool type {typ} is not in registry tool_types for {d}")
                    elif x["tool"] != b["name"]:
                        errs.append(f"{where}: tool type {typ} is {x['tool']} in registry tool_types for {d}, not {b['name']}")
                    elif x.get("runs", side) != side:
                        errs.append(f"{where}: tool type {typ} runs on the {x['runs']} in registry tool_types for {d}, not the {side}")


def check_model(where, m, p, prov, offer=None):
    """Everything a model file, or an offer's merged view, must satisfy. p publishes the model; prov serves it."""
    if p is not None and m["family"] not in {x["key"] for x in p.get("families", [])}:
        errs.append(f"{where}: family {m['family']} is not in {p['key']}/provider.json")
    if prov.get("sites"):
        if not m.get("dialects") and served_sites(m, prov):
            errs.append(f"{where}: no dialects though {prov['key']} serves an API")
        check_serving(where, m, prov)
    else:
        for x in ("dialects", "sites", "regions", "scopes", "modes", "prices", "apis", "inference_geos"):
            if x in m:
                errs.append(f"{where}: {x} though {prov['key']} serves no API of its own")
    th = m.get("thinking", {})
    tool_types = {t for side in ("server", "client") for b in (m.get("tools") or {}).get(side) or [] for t in b.get("types", [])}
    for a in m.get("apis", []) + m.get("sites", []) + [y for x in m.get("sites", []) for y in x.get("apis", [])]:
        tool_types |= {t for side in ("server", "client") for b in (a.get("tools") or {}).get(side) or [] for t in b.get("types", [])}
    ctx = dict(pctx[prov["key"]], **{
        "model.regions": m.get("regions", []), "model.modes": {x["name"] for x in m.get("modes", [])},
        "model.dialects": m.get("dialects", []), "model.inference_geos": (m.get("inference_geos") or {}).get("values", []),
        "model.thinking.modes": {x["name"] for x in th.get("modes", [])},
        "model.thinking.levels": {x["name"] for x in th.get("levels", [])}, "model.tools.types": tool_types,
        "model.text_modes": [x["mode"] for x in m.get("text_modes", [])],
        "model.output_resolutions": [x["resolution"] for x in (m.get("image") or {}).get("outputs", []) + (m.get("video") or {}).get("output_modes", []) if "resolution" in x],
        "model.parameters": param_map(prov.get("parameters", []), m.get("parameters", []),
                                      [(a["dialect"], a.get("parameters", [])) for a in m.get("apis", [])], m.get("dialects", []))})
    ctx["modes"] = ctx["model.modes"]
    ctx["model.doc"] = m
    # thinking-level aliases are model facts naming the publisher's endpoints; an offer's view inherits them
    ctx["own.endpoints"] = ctx["provider.endpoints"] if offer is None else None
    check_capabilities(where, m, ctx)
    check_kinds(where, m, m.get("dialects", []))
    check_headerless_displays(where, m)
    check_thinking_off(where, m.get("thinking"))
    for a in m.get("apis", []) + m.get("sites", []):
        if a.get("thinking"):
            check_thinking_off(f"{where} {a.get('dialect') or a.get('site')}", merge(m.get("thinking"), a["thinking"]))
    def block_ctx(*blocks):
        """The context of conditions in an apis block or site listing: thinking modes and levels as that view has
        them, and in a dialect's block the parameters of that dialect."""
        t = th
        for b in blocks:
            t = merge(t, b.get("thinking")) if b.get("thinking") else t
        out = dict(ctx, **{"model.thinking.modes": {x["name"] for x in (t or {}).get("modes", [])},
                           "model.thinking.levels": {x["name"] for x in (t or {}).get("levels", [])}})
        dl = next((b["dialect"] for b in reversed(blocks) if b.get("dialect")), None)
        if dl:
            out["model.parameters"] = param_map(prov.get("parameters", []), m.get("parameters", []),
                                                [(a["dialect"], a.get("parameters", [])) for a in m.get("apis", [])
                                                 + [y for b in blocks for y in b.get("apis", [])]],
                                                m.get("dialects", []), dl)
        return out
    for a in m.get("apis", []):
        check_capabilities(f"{where} api {a['dialect']}", a, block_ctx(a))
    check_tool_types(where, m)
    for x in m.get("sites", []):
        lw = f"{where} site {x['site']} {x.get('regions', '')} {x.get('scopes', '')} {x.get('endpoints', '')}"
        check_capabilities(lw, x, block_ctx(x))
        check_constraints(lw, x.get("constraints"), block_ctx(x))
        for path in x.get("unknown", []):
            if not path_ok(path):
                errs.append(f"{lw}: unknown path {path} is not a model field")
        seen_l = set()
        for a in x.get("apis", []):
            aw = f"{lw} api {a['dialect']}"
            if a["dialect"] not in m.get("dialects", []):
                errs.append(f"{aw}: dialect not in dialects")
            if a["dialect"] in seen_l:
                errs.append(f"{aw}: twice")
            seen_l.add(a["dialect"])
            api = next((y for y in m.get("apis", []) if y["dialect"] == a["dialect"]), {})
            check_capabilities(aw, a, block_ctx(api, x, a))
            check_constraints(aw, a.get("constraints"), block_ctx(api, x, a))
            if a.get("thinking"):
                check_thinking_off(aw, merge(merge(merge(m.get("thinking"), api.get("thinking")), x.get("thinking")), a["thinking"]))
            for path in a.get("unknown", []):
                if not path_ok(path):
                    errs.append(f"{aw}: unknown path {path} is not a model field")
    for c in m.get("conflicts", []):
        if c.get("undecided") and not c.get("written", "").startswith("Neither"):
            errs.append(f"{where}: undecided conflict about {c['about']} needs a written that starts with Neither")
        about = c["about"]
        if about.startswith("apis."):
            dl = next((x for x in m.get("dialects", []) if about == "apis." + x or about.startswith("apis." + x + ".")), None)
            if dl is None:
                errs.append(f"{where}: conflict about {about}: no such dialect")
                continue
            about = about[len("apis." + dl) + 1:] or "dialects"
        if about.split(".")[0] in ("modes",) and len(about.split(".")) == 2:
            if about.split(".")[1] not in ctx["modes"]:
                errs.append(f"{where}: conflict about unknown mode {about}")
        elif about.split(".")[0] in ("ids", "model") and offer is not None:
            pass
        elif not path_ok(about):
            errs.append(f"{where}: conflict about {c['about']} is not a model field")
    # an offer's view carries the model's constraints too; they are checked in the model file
    check_constraints(where, (offer or {}).get("constraints") if offer is not None else m.get("constraints"), ctx)
    for b in [m] + m.get("apis", []):
        for r in ((b.get("thinking") or {}).get("replay") or {}).get("rules", []):
            check_conditions(where, r.get("when", []), ctx if b is m else block_ctx(b))
    check_books(where, m.get("prices"), ctx, prov)
    check_tariffs(where, m.get("prices"), m)
    check_migration(where, m.get("migration"), ctx, prov, offer)
    check_fallback_credit(where, m.get("fallback_credit"), prov, offer)
    check_access(where, m.get("access_conditions"), prov)
    for x in m.get("sites", []):
        check_migration(f"{where} site {x['site']}", x.get("migration"), ctx, prov, offer)
        check_fallback_credit(f"{where} site {x['site']}", x.get("fallback_credit"), prov, offer)
        check_access(f"{where} site {x['site']}", x.get("access_conditions"), prov)
    for blk in [m] + m.get("apis", []) + m.get("sites", []) + [a for x in m.get("sites", []) for a in x.get("apis", [])]:
        seen_f = set()
        for of in (blk.get("text") or {}).get("output_fields", []):
            if of["dialect"] not in m.get("dialects", []):
                errs.append(f"{where}: output field {of['field']} on dialect {of['dialect']} the file does not serve")
            if (of["dialect"], of["field"]) in seen_f:
                errs.append(f"{where}: output field {of['field']} on {of['dialect']} twice")
            seen_f.add((of["dialect"], of["field"]))
            if "default" in of and "max" in of and of["default"] > of["max"] and not any(
                    c["about"].startswith("text.output_fields") for c in m.get("conflicts", [])):
                errs.append(f"{where}: output field {of['field']} default above max (and no conflicts entry about it)")
        for om in (blk.get("video") or {}).get("output_modes", []):
            for it in om.get("follows_input_tolerance", {}):
                if it not in om.get("follows_input", []):
                    errs.append(f"{where}: an output mode has a tolerance for {it}, which does not follow the input")
        for t in (blk.get("image") or {}).get("transparency", []):
            check_conditions(where, t.get("when", []), ctx)
        for x in (blk.get("image") or {}).get("when", []) + (blk.get("video") or {}).get("output_encodings", []) \
                + blk.get("request_field_defaults", []):
            check_conditions(where, x.get("when", []), ctx)
        ca = blk.get("cache") or {}
        for x in ca.get("by_mode", []):
            if ca.get("modes") and x["mode"] not in ca["modes"]:
                errs.append(f"{where}: cache minimum for mode {x['mode']}, which is not one of its cache modes")
        for x in blk.get("parameters", []):
            for d in x.get("defaults", []):
                check_conditions(where, d["when"], ctx)
                if x.get("values") and d["value"] not in x["values"]:
                    errs.append(f"{where}: parameter {x['name']} defaults to {d['value']}, not one of its values")
            if x.get("values") and "default" in x and x["default"] not in x["values"]:
                errs.append(f"{where}: parameter {x['name']} defaults to {x['default']}, not one of its values")
            if x.get("dialect") and x["dialect"] not in REG["dialects"]:
                errs.append(f"{where}: parameter {x['name']} of unknown dialect {x['dialect']}")
            for v in x.get("value_meanings", []):
                check_conditions(where, v.get("when", []), ctx)
                if x.get("values") and v["value"] not in x["values"]:
                    errs.append(f"{where}: parameter {x['name']} gives a meaning to {v['value']}, not one of its values")
            for fm in x.get("forms", []):
                check_conditions(where, fm.get("when", []), ctx)
            if x.get("forms") and "default" in x and not any(
                    x["default"] in fm.get("values", []) or "dimensions" in fm and re.fullmatch(r"[1-9][0-9]*x[1-9][0-9]*", x["default"])
                    for fm in x["forms"]):
                errs.append(f"{where}: parameter {x['name']} defaults to {x['default']}, which none of its forms takes")
            if "step" in x and "max" in x and (Decimal(x["max"]) - Decimal(x["min"])) % Decimal(x["step"]) != 0:
                errs.append(f"{where}: parameter {x['name']}: max is not min plus a multiple of step")
    if m.get("versions") and m.get("versioning") != "moving":
        errs.append(f"{where}: versions, but versioning is not moving")
    if sum(1 for x in m.get("versions", []) if x.get("current")) > 1:
        errs.append(f"{where}: more than one current version")
    vo = (m.get("variant_of") or {}).get("id")
    if vo is not None and (vo not in ids or ids[vo] == m["id"]):
        errs.append(f"{where}: variant of {vo}, which is not another model in the catalog")
    for sv in m.get("served_via", []):
        if sv["tool"] not in REG["tools"]:
            errs.append(f"{where}: served via unknown tool {sv['tool']}")
        for dl in sv.get("dialects", []):
            if dl not in REG["dialects"]:
                errs.append(f"{where}: served via unknown dialect {dl}")
    for g in th.get("reads_blocks_from", []):
        for x in g.get("models", []):
            if x not in models:
                errs.append(f"{where}: reads blocks from unknown model {x}")
        for x in g.get("families", []):
            if x not in {fm["key"] for fm in p.get("families", [])}:
                errs.append(f"{where}: reads blocks from unknown family {x}")
    levels = {l["name"] for l in th.get("levels", [])}
    for md in th.get("modes", []):
        for l in md.get("levels", []):
            if l not in levels:
                errs.append(f"{where}: thinking mode {md['name']} names unknown level {l}")
    for l in th.get("levels", []):
        if l.get("treated_as") is not None and (l["treated_as"] not in levels or l["treated_as"] == l["name"]):
            errs.append(f"{where}: level {l['name']} treated as unknown level {l['treated_as']}")
    for x in m.get("legacy_ids", []):
        check_conditions(where, x.get("when", []), ctx)
        if x.get("thinking_level") is not None and x["thinking_level"] not in levels:
            errs.append(f"{where}: legacy id {x['id']} names unknown level {x['thinking_level']}")
    for x in (m.get("text") or {}).get("when", []):
        check_conditions(where, x["when"], ctx)
    for k in (m.get("text") or {}).get("as_published", {}):
        if k in m["text"]:
            errs.append(f"{where}: text.{k} both as a count and as published")
    if m.get("text", {}).get("output_unlimited") and "max_output_tokens" in m["text"]:
        errs.append(f"{where}: output_unlimited with max_output_tokens")
    seen = set()
    for a in m.get("apis", []):
        aw = f"{where} api {a['dialect']}"
        if a["dialect"] not in m.get("dialects", []):
            errs.append(f"{aw}: dialect not in dialects")
        if a["dialect"] in seen:
            errs.append(f"{aw}: twice")
        seen.add(a["dialect"])
        check_constraints(aw, a.get("constraints"), block_ctx(a))
        for path in a.get("unknown", []):
            if not path_ok(path):
                errs.append(f"{aw}: unknown path {path} is not a model field")


def param_map(provider, own, by_dialect, dialects, dialect=None):
    """The parameters conditions may name, by name and key. A parameter is keyed by (dialect, name): an apis block's
    by its dialect, a file parameter by its own dialect where that is one the file is called with, else by none.
    For one dialect (a condition in its apis block) the parameters of no dialect and of that one; for the whole
    file every definition, a name defined per dialect with value lists taking any of their values."""
    defs = [(x.get("dialect") if x.get("dialect") in dialects else None, x) for x in provider + own] \
        + [(dl, x) for dl, xs in by_dialect for x in xs]
    if dialect is not None:
        defs = [(dl, x) for dl, x in defs if dl in (None, dialect)]
    out = {}
    for dl, x in defs:
        for k in {x["name"], x.get("key", x["name"])}:
            prev = out.get(k)
            if dialect is None and prev is not None and "values" in prev and "values" in x:
                x = dict(x, values=prev["values"] + [v for v in x["values"] if v not in prev["values"]])
            out[k] = x
    return out


def check_ids(where, ids, d, prov):
    """Ids with where they are used (offer ids, site listing ids): geos, regions, dialects and endpoints the file declares."""
    geos = (d.get("inference_geos") or {}).get("values", [])
    eps = {e["key"] for s in prov.get("sites", []) for e in s["endpoints"] if "key" in e}
    for x in ids:
        if "inference_geo" in x and x["inference_geo"] not in geos:
            errs.append(f"{where}: id {x['id']} names unknown inference geo {x['inference_geo']}")
        for r in x.get("regions", []) + x.get("undecided_regions", []):
            if r not in d.get("regions", []):
                errs.append(f"{where}: id {x['id']} names region {r} the file does not list")
        if set(x.get("regions", [])) & set(x.get("undecided_regions", [])):
            errs.append(f"{where}: id {x['id']} lists a region both as served and as undecided")
        for dl in x.get("dialects", []):
            if dl not in d.get("dialects", []):
                errs.append(f"{where}: id {x['id']} names dialect {dl} the file does not list")
        for e in x.get("endpoints", []):
            if e not in eps:
                errs.append(f"{where}: id {x['id']} names unknown endpoint {e}")
        for op in x.get("operations", []):
            if op not in REG["operations"]:
                errs.append(f"{where}: id {x['id']} names unknown operation {op} (registry operations)")


for mid, (f, m, p) in models.items():
    check_model(rel(f), m, p, p)
    for x in m.get("sites", []):
        check_ids(rel(f), x.get("ids", []), m, p)

for f, o, prov, target in offers:
    where = rel(f)
    if target is None:
        v = view({"id": o["ids"][0]["id"]}, o)
        check_model(where, v, None, prov, offer=o)
    else:
        v = view(target[1], o)
        check_model(where, v, target[2], prov, offer=o)
    check_ids(where, o["ids"], o, prov)
    sw = o.get("same_weights_as")
    if sw is not None and (sw == o["ids"][0]["id"] or not any(sw == x[1]["ids"][0]["id"] for x in offers if x[2] is prov)):
        errs.append(f"{where}: same weights as {sw}, which is not the first id of another offer of {prov['key']}")
    for path in o.get("unknown", []):
        if not path_ok(path):
            errs.append(f"{where}: unknown path {path} is not a model field")

for k, p in providers.items():
    where = f"{k}/provider.json"
    for x in p.get("packs", []):
        for i in x.get("models", []):
            if i not in ids:
                errs.append(f"{where}: pack {x['key']} covers {i}, which is not in the catalog")
    for s in p.get("sites", []):
        for pl in s.get("plans", []):
            for i in pl.get("models", []):
                if i not in ids:
                    errs.append(f"{where} site {s['key']}: plan {pl['key']} covers {i}, which is not in the catalog")
        for e in s["endpoints"]:
            for mp in e.get("id_mapping", []):
                for i in [mp["model"]] + ([mp["billed_as"]] if "billed_as" in mp else []):
                    if i not in ids:
                        errs.append(f"{where} site {s['key']}: endpoint {e['base_url']} maps to {i}, which is not in the catalog")
    for sv in p.get("services", []):
        sw = f"{where} service {sv['key']}"
        if not p.get("sites"):
            errs.append(f"{sw}: a service though {k} serves no API of its own")
            continue
        check_serving(sw, sv, p)
        for i in sv.get("models", []) + [i for x in sv.get("sites", []) for i in x.get("models", [])]:
            if i not in ids:
                errs.append(f"{sw}: accepts model {i}, which is not in the catalog")
        sctx = dict(pctx[k], **{"model.parameters": {n: x for x in p.get("parameters", []) + sv.get("parameters", [])
                                                     for n in {x["name"], x.get("key", x["name"])}}, "model.doc": sv})
        want = {"speech_synthesis": "speech", "transcription": "transcriptions", "embedding": "embeddings"}.get(sv["kind"])
        if want and "dialect" in sv and KIND.get(sv["dialect"]) != want:
            errs.append(f"{sw}: a {sv['kind']} service on {sv['dialect']}, which is not a {want} dialect")
        if "dialect" not in sv and sv["kind"] != "voice_creation":
            errs.append(f"{sw}: no dialect")
        check_media(sw, sv, sctx)
        for x in sv.get("sites", []):
            check_media(f"{sw} site {x['site']}", x, sctx)
        check_kinds(sw, sv, [sv["dialect"]] if "dialect" in sv else [])
        check_constraints(sw, sv.get("constraints"), dict(sctx, modes=set()))
        check_books(sw, sv.get("prices"), sctx, p)
        check_tariffs(sw, sv.get("prices"), sv)

# ---------------------------------------------------------------- source tables


def refs(v, out):
    """Every citation {ref, note?} in a document."""
    if isinstance(v, dict):
        if "ref" in v and set(v) <= {"ref", "note"} and isinstance(v["ref"], str):
            out.append(v["ref"])
            return
        for x in v.values():
            refs(x, out)
    elif isinstance(v, list):
        for x in v:
            refs(x, out)


def check_table(where, table, cited):
    """Every key cited is in the table, every entry is cited, no URL is in it twice."""
    for k in sorted(set(cited) - set(table)):
        errs.append(f"{where}: cites unknown source {k}")
    for k in sorted(set(table) - set(cited)):
        errs.append(f"{where}: source {k} is cited nowhere")
    seen = {}
    for k, p in table.items():
        if p["url"] in seen:
            errs.append(f"{where}: {p['url']} is both {seen[p['url']]} and {k}")
        seen[p["url"]] = k


for k in providers:
    sf = os.path.join(cat, k, "sources.json")
    table = json.load(open(sf))["sources"] if os.path.exists(sf) else {}
    cited = []
    for f in glob.glob(os.path.join(cat, k, "**", "*.json"), recursive=True):
        if f != sf:
            refs(json.load(open(f)), cited)
    check_table(f"{k}/sources.json", table, cited)
cited = []
refs({x: y for x, y in REG.items() if x != "sources"}, cited)
check_table("registry.json", REG.get("sources", {}), cited)


# ---------------------------------------------------------------- formatting

for f in fmt.files([os.path.join(root, "catalog"), os.path.join(root, "schema")]):
    text = open(f, encoding="utf-8").read()
    if fmt.canonical(text) != text:
        errs.append(f"{os.path.relpath(f, root)}: not in canonical form (run python3 tools/format.py)")

print(f"{len(models)} models, {len(offers)} offers, {len(providers)} providers: " + ("ok" if not errs else f"{len(errs)} problems"))
for e in errs:
    print("  " + e)
sys.exit(1 if errs else 0)
