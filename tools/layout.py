"""The catalog's file layout, as Go's catalog.Slug, catalog.ModelPath and catalog.OfferPath state it.

A model file is <provider>/models/<slug of its id>.json; an offer file <platform>/offers/<publisher, or _ for an
offer naming no model>/<slug of its first id>.json. tools/testdata/slugs.json holds ids and their slugs, which
tools/lint_test.py and the Go tests both check.
"""
import re


def slug(i):
    """The file name stem of an id: ASCII letters lower-cased, every other character outside a-z, 0-9, ".", "_" and
    "-" replaced by one "-"."""
    return re.sub(r"[^a-z0-9._-]", "-", re.sub(r"[A-Z]+", lambda m: m.group().lower(), i))

