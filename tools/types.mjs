// Writes types/catalog.d.ts, the TypeScript types of the catalog bundle (schema/bundle.schema.json), from the
// JSON Schemas in schema/.
//
// Run: node tools/types.mjs [--check]   (npm run types; npm run types-check fails when the file is stale)
//
// Every schema root and $defs entry the bundle reaches becomes one exported type, named after it (CatalogBundle, SourceTable,
// Registry, Provider, Model, Offer, PriceBook, ...); a $def whose name another schema also defines is prefixed
// with its schema's name. A reference into a type's properties is an indexed access (NonNullable<Model["thinking"]>),
// so no shape is written twice. Descriptions become doc comments. Only what TypeScript can state is kept: types,
// properties, required members, enums and constants, unions (oneOf, anyOf) and intersections (allOf, $ref with
// siblings). Constraints that only narrow values (patterns, lengths, if/then/else, not, required-only branches)
// are left to the schemas. $schema members are left out: bundle documents do not carry them.
import { readFileSync, readdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const schemaDir = "schema";
const outFile = join("types", "catalog.d.ts");
const check = process.argv.includes("--check");

const docs = {};
for (const f of readdirSync(schemaDir).filter(f => f.endsWith(".schema.json")).sort()) {
  docs[f] = JSON.parse(readFileSync(join(schemaDir, f), "utf8"));
}

const pascal = s => s.replace(/(^|[_\-.])([a-z0-9])/g, (_, __, c) => c.toUpperCase());
const rootName = { "bundle.schema.json": "CatalogBundle", "sources.schema.json": "SourceTable" };
const fileTypeName = f => rootName[f] ?? pascal(f.replace(".schema.json", ""));

// Names: every root, and every $def (prefixed with its schema's name where the plain name is taken twice).
const defCount = {};
for (const [f, d] of Object.entries(docs)) {
  if (f !== "common.schema.json") defCount[fileTypeName(f)] = (defCount[fileTypeName(f)] ?? 0) + 1;
  for (const k of Object.keys(d.$defs ?? {})) defCount[pascal(k)] = (defCount[pascal(k)] ?? 0) + 1;
}
const nameOf = (file, def) => {
  if (def === undefined) return fileTypeName(file);
  const plain = pascal(def);
  return defCount[plain] > 1 && file !== "common.schema.json" ? fileTypeName(file) + plain : plain;
};
{
  const seen = {};
  for (const [f, d] of Object.entries(docs)) {
    for (const n of [...(f === "common.schema.json" ? [] : [nameOf(f)]), ...Object.keys(d.$defs ?? {}).map(k => nameOf(f, k))]) {
      if (seen[n]) throw new Error(`type name ${n} from ${seen[n]} and ${f}`);
      seen[n] = f;
    }
  }
}

// A type expression and how tightly it binds: atom, union or intersection.
const t = (code, prec = "atom") => ({ code, prec });
const paren = (x, ...loose) => (loose.includes(x.prec) ? `(${x.code})` : x.code);
const union = xs => {
  const codes = [...new Set(xs.map(x => paren(x)))];
  if (codes.includes("unknown")) return t("unknown");
  return codes.length === 1 ? xs.find(x => paren(x) === codes[0]) : t(codes.join(" | "), "union");
};
const intersect = xs => {
  const parts = xs.filter(x => x.code !== "unknown");
  const codes = [...new Set(parts.map(x => paren(x, "union")))];
  if (codes.length === 0) return t("unknown");
  return codes.length === 1 ? parts.find(x => paren(x, "union") === codes[0]) : t(codes.join(" & "), "inter");
};

const queue = [];
const wanted = new Map(); // name -> {file, def}
const want = (file, def) => {
  const n = nameOf(file, def);
  if (!wanted.has(n)) {
    wanted.set(n, { file, def });
    queue.push(n);
  }
  return n;
};

const resolveRef = (ref, file) => {
  const [f, frag = ""] = ref.split("#");
  const target = f || file;
  if (!docs[target]) throw new Error(`${file}: $ref ${ref}: no schema ${target}`);
  const segs = frag.split("/").filter(Boolean);
  return { file: target, segs };
};

// The schema node a reference points to.
const node = (file, segs) => segs.reduce((n, s) => n?.[s], docs[file]);

// The type a $ref names: a named type, or an indexed access into one.
const refType = (ref, file) => {
  const { file: f, segs } = resolveRef(ref, file);
  if (node(f, segs) === undefined) throw new Error(`${file}: $ref ${ref} points nowhere`);
  let base, rest;
  if (segs[0] === "$defs") [base, rest] = [want(f, segs[1]), segs.slice(2)];
  else [base, rest] = [want(f), segs];
  let code = base;
  for (let i = 0; i < rest.length; i++) {
    if (rest[i] === "properties") code = `NonNullable<${code}[${JSON.stringify(rest[++i])}]>`;
    else if (rest[i] === "items") code = `NonNullable<${code}>[number]`;
    else throw new Error(`${file}: $ref ${ref}: cannot name ${rest.slice(i).join("/")}`);
  }
  return t(code);
};

// The literal values a schema allows, where it is an enum or a constant (following $refs); null otherwise.
const literals = (s, file) => {
  if (s.$ref) {
    const { file: f, segs } = resolveRef(s.$ref, file);
    return literals(node(f, segs), f);
  }
  if ("const" in s) return [s.const];
  return s.enum ?? null;
};

const literal = v => t(JSON.stringify(v));
const ident = k => (/^[A-Za-z_$][A-Za-z0-9_$]*$/.test(k) ? k : JSON.stringify(k));
const doc = (text, ind) => {
  if (!text) return "";
  const lines = text.replace(/\*\//g, "*\\/").split("\n");
  return `${ind}/**\n${lines.map(l => `${ind} *${l ? " " + l : ""}`).join("\n")}\n${ind} */\n`;
};

const scalar = { string: "string", number: "number", integer: "number", boolean: "boolean", null: "null" };

// typeOf returns a schema's type, or null for a schema that states no type (only constraints).
function typeOf(s, file, ind) {
  if (s === true || s === undefined) return t("unknown");
  if (s === false) return t("never");
  const parts = [];
  if (s.$ref) parts.push(refType(s.$ref, file));
  const own = ownType(s, file, ind);
  if (own) parts.push(own);
  for (const p of s.allOf ?? []) {
    const x = typeOf(p, file, ind);
    if (x) parts.push(x);
  }
  for (const k of ["oneOf", "anyOf"]) {
    if (!s[k]) continue;
    const xs = s[k].map(p => typeOf(p, file, ind));
    if (xs.every(Boolean)) parts.push(union(xs));
  }
  return parts.length ? intersect(parts) : null;
}

function ownType(s, file, ind) {
  if ("const" in s) return literal(s.const);
  if (s.enum) return union(s.enum.map(literal));
  const types = s.type === undefined ? [] : [s.type].flat();
  if (!types.length) {
    if (s.properties || s.additionalProperties !== undefined || s.patternProperties) types.push("object");
    else if (s.items) types.push("array");
  }
  if (!types.length) return null;
  return union(types.map(ty => {
    if (ty === "object") return objectType(s, file, ind);
    if (ty === "array") {
      const item = s.items === undefined ? t("unknown") : typeOf(s.items, file, ind) ?? t("unknown");
      return t(`${paren(item, "union", "inter")}[]`);
    }
    return t(scalar[ty]);
  }));
}

function objectType(s, file, ind) {
  const inner = ind + "  ";
  const required = new Set(s.required ?? []);
  const members = [];
  const propTypes = [];
  for (const [k, p] of Object.entries(s.properties ?? {})) {
    if (k === "$schema") continue;
    const x = typeOf(p, file, inner) ?? t("unknown");
    propTypes.push(x);
    members.push(`${doc(p.description, inner)}${inner}${ident(k)}${required.has(k) ? "" : "?"}: ${x.code};`);
  }
  const extra = [];
  if (s.additionalProperties !== undefined && s.additionalProperties !== false) {
    extra.push(typeOf(s.additionalProperties, file, inner) ?? t("unknown"));
  }
  for (const p of Object.values(s.patternProperties ?? {})) extra.push(typeOf(p, file, inner) ?? t("unknown"));
  if (!extra.length && s.additionalProperties === undefined && !s.properties && !s.patternProperties) extra.push(t("unknown"));
  if (extra.length) {
    const value = union(extra);
    const keys = s.propertyNames && literals(s.propertyNames, file);
    if (keys && !members.length) {
      const keyType = s.propertyNames.$ref ? refType(s.propertyNames.$ref, file) : union(keys.map(literal));
      return t(`{\n${inner}[K in ${keyType.code}]?: ${value.code};\n${ind}}`);
    }
    members.push(`${inner}[k: string]: ${union([...propTypes, value]).code};`);
  }
  return t(members.length ? `{\n${members.join("\n")}\n${ind}}` : "{}");
}

// Emit the bundle's types: the root first, then every type it reaches, by name.
want("bundle.schema.json");
const out = new Map();
while (queue.length) {
  const n = queue.shift();
  const { file, def } = wanted.get(n);
  const s = def === undefined ? docs[file] : docs[file].$defs[def];
  const x = typeOf(s, file, "") ?? t("unknown");
  const head = doc([s.title, s.description].filter(Boolean).join("\n\n"), "");
  const plainObject = x.prec === "atom" && x.code.startsWith("{\n") && x.code.endsWith("}") && !x.code.includes("\n  [K in ");
  out.set(n, plainObject ? `${head}export interface ${n} ${x.code}\n` : `${head}export type ${n} = ${x.code};\n`);
}
const names = [...out.keys()];
const ordered = [names[0], ...names.slice(1).sort()];
const text = `// Generated by tools/types.mjs from schema/*.schema.json. Do not edit: run npm run types.
// The catalog bundle (schema/bundle.schema.json) that go run ./cmd/catalog-export writes as catalog.json.

${ordered.map(n => out.get(n)).join("\n")}`;

if (check) {
  let have = "";
  try { have = readFileSync(outFile, "utf8"); } catch { /* missing: stale */ }
  if (have !== text) {
    console.error(`${outFile} is stale: run npm run types`);
    process.exit(1);
  }
  console.log(`${outFile} is up to date`);
} else {
  writeFileSync(outFile, text);
  console.log(`wrote ${outFile} (${ordered.length} types)`);
}
