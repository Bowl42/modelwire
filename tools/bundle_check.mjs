// Exports the catalog bundle (go run ./cmd/catalog-export) into a temporary directory and checks it twice: against
// schema/bundle.schema.json, and against types/catalog.d.ts by type-checking it as a TypeScript value of type
// CatalogBundle (so the committed types accept the catalog as it is).
//
// Run: node tools/bundle_check.mjs   (npm run bundle-check; needs go)
import Ajv from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import { execFileSync } from "node:child_process";
import { copyFileSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const dir = mkdtempSync(join(tmpdir(), "catalog-bundle-"));
try {
  execFileSync("go", ["run", "./cmd/catalog-export", "-o", dir], { stdio: ["ignore", "ignore", "inherit"] });
  const text = readFileSync(join(dir, "catalog.json"), "utf8");
  const bundle = JSON.parse(text);

  const ajv = new Ajv({ allErrors: true, strict: true, strictTypes: false, strictRequired: false });
  addFormats(ajv);
  for (const f of readdirSync("schema").filter(f => f.endsWith(".schema.json"))) {
    ajv.addSchema(JSON.parse(readFileSync(join("schema", f), "utf8")));
  }
  const validate = ajv.getSchema("https://raw.githubusercontent.com/Bowl42/modelwire/main/schema/bundle.schema.json");
  if (!validate(bundle)) {
    for (const e of validate.errors.slice(0, 20)) console.error(`bundle${e.instancePath} ${e.message}`);
    throw new Error("the bundle does not validate against schema/bundle.schema.json");
  }

  copyFileSync(join("types", "catalog.d.ts"), join(dir, "catalog.d.ts"));
  writeFileSync(join(dir, "check.ts"),
    `import type { CatalogBundle } from "./catalog.js";\nexport const bundle: CatalogBundle = ${text};\n`);
  try {
    execFileSync(join("node_modules", ".bin", "tsc"),
      ["--noEmit", "--strict", "--target", "es2022", "--module", "nodenext", join(dir, "check.ts")],
      { encoding: "utf8" });
  } catch (e) {
    console.error(String(e.stdout).split("\n").slice(0, 20).map(l => l.slice(0, 400)).join("\n"));
    throw new Error("types/catalog.d.ts does not accept the bundle");
  }
  const providers = Object.values(bundle.providers);
  console.log(`bundle valid and typed: format ${bundle.format}, ${Buffer.byteLength(text)} bytes, ${providers.length} providers, ` +
    `${providers.reduce((n, p) => n + p.models.length, 0)} models, ${providers.reduce((n, p) => n + p.offers.length, 0)} offers, ${bundle.digest}`);
} catch (e) {
  console.error(e.message);
  process.exitCode = 1;
} finally {
  rmSync(dir, { recursive: true, force: true });
}
