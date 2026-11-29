import Ajv from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join, basename } from "node:path";
const [schemaDir, outDir] = [process.argv[2] ?? "schema", process.argv[3] ?? "catalog"];
const ajv = new Ajv({ allErrors: true, strict: true, strictTypes: false, strictRequired: false });
addFormats(ajv);
const byName = {};
for (const f of readdirSync(schemaDir).filter(f => f.endsWith(".schema.json"))) {
  const s = JSON.parse(readFileSync(join(schemaDir, f), "utf8"));
  ajv.addSchema(s);
  byName[basename(f, ".schema.json")] = s.$id;
}
const files = [];
(function walk(d) { for (const e of readdirSync(d)) { const p = join(d, e); statSync(p).isDirectory() ? walk(p) : p.endsWith(".json") && !e.startsWith("_report") && files.push(p); } })(outDir);
const errs = {}; const per = {};
for (const f of files) {
  const doc = JSON.parse(readFileSync(f, "utf8"));
  const name = doc.$schema.split("/").pop().replace(".schema.json", "");
  const v = ajv.getSchema(byName[name]);
  per[name] = (per[name] || 0) + 1;
  if (!v(doc)) for (const e of v.errors) { const k = `${name}: ${e.instancePath.replace(/\/\d+/g, "/*")} ${e.message}`; (errs[k] ||= []).push(f.replace(outDir + "/", "")); }
}
console.log("files by schema:", per);
const keys = Object.keys(errs);
console.log(keys.length ? `${keys.length} distinct errors:` : "all valid");
for (const k of keys) console.log(` ${errs[k].length}x ${k}   e.g. ${errs[k].slice(0, 2).join(", ")}`);
process.exit(keys.length ? 1 : 0);
