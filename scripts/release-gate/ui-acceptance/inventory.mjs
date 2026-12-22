// L0 inventory for the 151 UI acceptance suite.
//
// The inventory is derived from the tracked product tree, never hand-maintained:
// App.tsx decides which resources exist, and each resource module decides which
// routes (list/show/create/edit) the UI registers. Coverage leaves require an
// explicit exemption entry with a reason, owner and review date — a missing
// resource can never quietly become "not applicable".
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

export const MIN_RESOURCES = 32;
export const MIN_EXPECTED_CASES = 60;

function walkFiles(dir, out = []) {
  if (!fs.existsSync(dir)) return out;
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name === "node_modules" || entry.name === "dist") continue;
      walkFiles(full, out);
    } else if (/\.(tsx?|jsx?)$/.test(entry.name) && !/\.(test|spec)\.(tsx?|jsx?)$/.test(entry.name) && !entry.name.endsWith(".d.ts")) {
      out.push(full);
    }
  }
  return out;
}

function resourceSourceFile(resourceDir, ident) {
  const candidates = [path.join(resourceDir, "index.tsx"), path.join(resourceDir, "index.ts")];
  for (const file of candidates) {
    if (fs.existsSync(file) && new RegExp(`export\\s+const\\s+${ident}\\b`).test(fs.readFileSync(file, "utf8"))) return file;
  }
  for (const file of walkFiles(resourceDir)) {
    if (new RegExp(`export\\s+const\\s+${ident}\\b`).test(fs.readFileSync(file, "utf8"))) return file;
  }
  return null;
}

function readResourceBlock(file, ident) {
  const source = fs.readFileSync(file, "utf8");
  const start = source.search(new RegExp(`export\\s+const\\s+${ident}\\b`));
  if (start < 0) return "";
  const rest = source.slice(start);
  const end = rest.search(/^\};?\s*$/m);
  return end >= 0 ? rest.slice(0, end + 2) : rest;
}

export function discoverSurface(repoRoot) {
  const webRoot = path.join(repoRoot, "web", "src");
  const appPath = path.join(webRoot, "App.tsx");
  const app = fs.readFileSync(appPath, "utf8");
  const imports = new Map();
  for (const line of app.split(/\r?\n/)) {
    const match = line.match(/^import\s*\{([^}]+)\}\s*from\s*["']\.\/(resources\/[^"']+)["']/);
    if (!match) continue;
    for (const raw of match[1].split(",")) {
      const ident = raw.trim().split(/\s+as\s+/).pop();
      if (ident) imports.set(ident, match[2]);
    }
  }

  const resources = [];
  for (const line of app.split(/\r?\n/)) {
    const match = line.match(/<Resource\s+\{\.\.\.(\w+)\}\s*\/>/);
    if (!match) continue;
    const ident = match[1];
    const spec = imports.get(ident);
    if (!spec) throw new Error(`App.tsx registers ${ident} but its import is not discoverable (refusing to silently drop it)`);
    const resourceDir = path.join(webRoot, spec);
    const file = resourceSourceFile(resourceDir, ident);
    if (!file) throw new Error(`resource export ${ident} not found under ${resourceDir}`);
    const block = readResourceBlock(file, ident);
    const nameMatch = block.match(/\bname\s*:\s*["']([^"']+)["']/);
    if (!nameMatch) throw new Error(`resource ${ident} has no string name`);
    const routes = ["list", "show", "create", "edit"].filter((kind) => new RegExp(`\\b${kind}\\s*:`).test(block));
    if (!routes.length) throw new Error(`resource ${ident} (${nameMatch[1]}) registers no UI route`);
    resources.push({
      ident,
      name: nameMatch[1],
      module: spec,
      file: path.relative(repoRoot, file).replaceAll("\\", "/"),
      routes,
      conditional: /\{approvalsEnabled\s*&&/.test(line) ? "approvalsEnabled" : null,
    });
  }

  const names = resources.map((item) => item.name);
  if (new Set(names).size !== names.length) throw new Error("duplicate resource names in App.tsx");

  const customRoutes = [];
  for (const match of app.matchAll(/<Route\s+path=["']([^"']+)["']/g)) customRoutes.push(match[1]);

  const files = walkFiles(webRoot);
  let interactiveSites = 0;
  let dialogUses = 0;
  let apiCallSites = 0;
  for (const file of files) {
    const text = fs.readFileSync(file, "utf8");
    interactiveSites += (text.match(/<(Button|button)\b|onClick=|onSubmit=/g) ?? []).length;
    dialogUses += (text.match(/<(Dialog|Sheet|AlertDialog|DropdownMenu)\b/g) ?? []).length;
    apiCallSites += (text.match(/\bapi\.(get|post|put|patch|delete)\b|\bfetch\(/g) ?? []).length;
  }

  return {
    app: path.relative(repoRoot, appPath).replaceAll("\\", "/"),
    resources,
    customRoutes,
    sourceStats: { files: files.length, interactiveSites, dialogUses, apiCallSites },
  };
}

export function expectedCases(surface) {
  const cases = [
    "auth.login",
    "auth.login-failure",
    "shell.sidebar",
    "shell.workbench-redirect",
    "dashboard.summary",
    "dashboard.usage",
    "dashboard.export",
    "states.error-injection",
    "states.empty-fixture",
    "role.viewer-visibility",
    "responsive.mobile",
    "regression.asset-governance.chat-wizard",
    "regression.dialog.scroll-baseline",
  ];
  for (const resource of surface.resources) {
    cases.push(`resource.${resource.name}.list`);
    if (resource.routes.includes("show")) cases.push(`resource.${resource.name}.show`);
    if (resource.routes.includes("create")) cases.push(`resource.${resource.name}.create`);
    if (resource.routes.includes("edit")) cases.push(`resource.${resource.name}.edit`);
  }
  return cases;
}

export function loadExemptions(repoRoot) {
  const file = path.join(repoRoot, "scripts", "release-gate", "ui-acceptance", "exemptions.json");
  return JSON.parse(fs.readFileSync(file, "utf8"));
}

export function exemptionForCase(exemptions, caseId) {
  return (exemptions.rules ?? []).find((rule) => rule.case === caseId) ?? null;
}

function ruleRegex(pattern) {
  return new RegExp(pattern);
}

export function exemptionForControl(exemptions, signature) {
  for (const rule of exemptions.controlRules ?? []) {
    if (!rule.reason || !rule.owner) continue;
    if (rule.route && rule.route !== signature.route) continue;
    if (rule.page && !ruleRegex(rule.page).test(signature.page)) continue;
    if (rule.role && !ruleRegex(rule.role).test(signature.role)) continue;
    if (rule.name && !ruleRegex(rule.name).test(signature.name)) continue;
    if (!rule.role && !rule.name) continue;
    return rule;
  }
  return null;
}

export function validateExemptions(exemptions, today = new Date()) {
  const errors = [];
  if (!exemptions.version || exemptions.version !== 1) errors.push("exemptions.version must be 1");
  if (!exemptions.owner) errors.push("exemptions.owner is required");
  if (!exemptions.reviewBy) errors.push("exemptions.reviewBy is required");
  const reviewBy = new Date(`${exemptions.reviewBy}T23:59:59Z`);
  if (Number.isNaN(reviewBy.getTime())) errors.push("exemptions.reviewBy is not a date");
  else if (reviewBy < today) errors.push(`exemptions expired on ${exemptions.reviewBy}`);
  for (const [index, rule] of (exemptions.rules ?? []).entries()) {
    const label = `rules[${index}]`;
    if (!rule.id) errors.push(`${label}.id is required`);
    if (!rule.case) errors.push(`${label}.case is required`);
    if (rule.case === "*" || (rule.case && /[\^$*+?()[\]]/.test(rule.case))) errors.push(`${label}.case must be an exact case id, not a pattern`);
    if (!rule.reason) errors.push(`${label}.reason is required`);
    if (!rule.owner) errors.push(`${label}.owner is required`);
  }
  for (const [index, rule] of (exemptions.controlRules ?? []).entries()) {
    const label = `controlRules[${index}]`;
    if (!rule.id) errors.push(`${label}.id is required`);
    if (!rule.reason) errors.push(`${label}.reason is required`);
    if (!rule.owner) errors.push(`${label}.owner is required`);
    if (!rule.role && !rule.name) errors.push(`${label} needs role or name`);
    if (rule.name === ".*" && !rule.route && !rule.page) errors.push(`${label} may not exempt every control`);
    for (const field of ["role", "name", "page"]) {
      if (!rule[field]) continue;
      try { new RegExp(rule[field]); } catch { errors.push(`${label}.${field} is not a valid regex`); }
    }
  }
  const ids = [...(exemptions.rules ?? []), ...(exemptions.controlRules ?? [])].map((rule) => rule.id);
  if (new Set(ids).size !== ids.length) errors.push("exemption ids must be unique");
  return errors;
}

export function checkInventory({ surface, exemptions, results, controls, today = new Date() }) {
  const failures = [];
  failures.push(...validateExemptions(exemptions, today));
  const resources = surface.resources ?? [];
  if (resources.length < MIN_RESOURCES) failures.push(`resource floor: found ${resources.length}, need >= ${MIN_RESOURCES}`);
  const expected = expectedCases(surface);
  if (expected.length < MIN_EXPECTED_CASES) failures.push(`expected case floor: found ${expected.length}, need >= ${MIN_EXPECTED_CASES}`);

  const byId = new Map((results ?? []).map((item) => [item.id, item]));
  const counts = { pass: 0, fail: 0, exempted: 0, other: 0 };
  for (const id of expected) {
    const result = byId.get(id);
    if (!result) {
      failures.push(`missing coverage result: ${id}`);
      counts.other++;
      continue;
    }
    if (result.status === "pass") counts.pass++;
    else if (result.status === "fail") { counts.fail++; failures.push(`failed coverage: ${id} — ${result.detail ?? "no detail"}`); }
    else if (result.status === "exempted") {
      const rule = exemptionForCase(exemptions, id);
      if (!rule) failures.push(`result ${id} is exempted without an exemptions.json entry`);
      else counts.exempted++;
    } else {
      counts.other++;
      failures.push(`coverage status ${result.status} is not accepted as pass: ${id}`);
    }
  }

  const known = new Set(expected);
  for (const result of results ?? []) {
    if (known.has(result.id)) continue;
    if (!String(result.id).startsWith("control.")) failures.push(`unknown result id: ${result.id}`);
  }

  let covered = 0;
  let disabled = 0;
  let exempted = 0;
  for (const control of controls ?? []) {
    if (control.status === "covered") { covered++; continue; }
    if (control.status === "disabled") { disabled++; continue; }
    if (control.status === "exempted") {
      if (!exemptionForControl(exemptions, control)) failures.push(`control exempted without rule: ${control.key}`);
      else exempted++;
      continue;
    }
    failures.push(`unclassified rendered control: ${control.key}`);
  }

  return {
    ok: failures.length === 0,
    failures,
    counts: { ...counts, expected: expected.length, observed: (results ?? []).length, controls: (controls ?? []).length, controlsCovered: covered, controlsDisabled: disabled, controlsExempted: exempted },
  };
}

export function selfTestInventory() {
  // A fixture large enough to satisfy the real floors, so a floor bump that
  // outgrows the fixture fails here instead of only against the product tree.
  const resources = [];
  for (let i = 0; i < MIN_RESOURCES; i++) {
    const name = i === 0 ? "demo" : `res${String(i).padStart(2, "0")}`;
    resources.push({ name, routes: i === 0 ? ["list"] : ["list", "show", "create", "edit"], conditional: null });
  }
  const surface = { resources, customRoutes: ["/workbench"] };
  const rules = [];
  for (let i = 0; i < 55; i++) rules.push({ id: `r${i}`, case: `pad.${i}`, reason: "test", owner: "test" });
  const exemptions = {
    version: 1,
    owner: "test",
    reviewBy: "2099-01-01",
    rules: [...rules, { id: "x1", case: "resource.res01.show", reason: "conditional", owner: "test" }],
    controlRules: [{ id: "c1", role: "^link$", reason: "nav", owner: "test" }],
  };
  const expected = expectedCases(surface);
  const baseResults = expected.map((id) => ({ id, status: id === "resource.res01.show" ? "exempted" : "pass" }));
  const ok = checkInventory({ surface, exemptions, results: baseResults, controls: [{ key: "a", role: "link", name: "x", status: "covered" }] });
  if (!ok.ok) return { ok: false, detail: `positive case failed: ${ok.failures.join("; ")}` };
  const missing = checkInventory({ surface, exemptions, results: baseResults.slice(0, -1), controls: [] });
  if (missing.ok) return { ok: false, detail: "missing result still passed" };
  const skipped = checkInventory({ surface, exemptions, results: baseResults.map((r) => r.id === "auth.login" ? { ...r, status: "skipped" } : r), controls: [] });
  if (skipped.ok) return { ok: false, detail: "skipped result still passed" };
  const failed = checkInventory({ surface, exemptions, results: baseResults.map((r) => r.id === "auth.login" ? { ...r, status: "fail", detail: "boom" } : r), controls: [] });
  if (failed.ok) return { ok: false, detail: "failed result still passed" };
  const unchecked = checkInventory({ surface, exemptions, results: baseResults.map((r) => r.id === "auth.login" ? { ...r, status: "unchecked" } : r), controls: [] });
  if (unchecked.ok) return { ok: false, detail: "unchecked result counted as pass" };
  const badControl = checkInventory({ surface, exemptions, results: baseResults, controls: [{ key: "b", role: "button", name: "dead", status: "unclassified" }] });
  if (badControl.ok) return { ok: false, detail: "unclassified control still passed" };
  const expired = checkInventory({ surface, exemptions: { ...exemptions, reviewBy: "2000-01-01" }, results: baseResults, controls: [] });
  if (expired.ok) return { ok: false, detail: "expired exemptions still passed" };
  const wildcard = validateExemptions({ ...exemptions, rules: [{ id: "w", case: "*", reason: "x", owner: "y" }] });
  if (!wildcard.length) return { ok: false, detail: "wildcard case exemption accepted" };
  const exemptedNoRule = checkInventory({ surface, exemptions: { ...exemptions, rules }, results: baseResults, controls: [] });
  if (exemptedNoRule.ok) return { ok: false, detail: "exemption without rule still passed" };
  const tooFew = checkInventory({ surface: { ...surface, resources: resources.slice(0, 2) }, exemptions, results: baseResults, controls: [] });
  if (tooFew.ok) return { ok: false, detail: "surface below resource floor still passed" };
  if (expected.length < MIN_EXPECTED_CASES) return { ok: false, detail: "fixture too small to exercise expectedCases" };
  return {
    ok: true,
    detail: "inventory positive, missing, skipped, failed, unchecked, unclassified-control, expired, wildcard, unregistered-exemption and floor cases behaved as specified",
  };
}

export function validateOffline(repoRoot) {
  const surface = discoverSurface(repoRoot);
  const exemptions = loadExemptions(repoRoot);
  const errors = validateExemptions(exemptions);
  if (surface.resources.length < MIN_RESOURCES) errors.push(`resource floor: found ${surface.resources.length}, need >= ${MIN_RESOURCES}`);
  const cases = expectedCases(surface);
  if (cases.length < MIN_EXPECTED_CASES) errors.push(`expected case floor: found ${cases.length}, need >= ${MIN_EXPECTED_CASES}`);
  for (const rule of exemptions.rules ?? []) {
    if (!cases.includes(rule.case)) errors.push(`exemption ${rule.id} targets unknown case ${rule.case}`);
  }
  return {
    ok: errors.length === 0,
    errors,
    resourceCount: surface.resources.length,
    caseCount: cases.length,
    sourceStats: surface.sourceStats,
    cases,
  };
}

function parseCli(argv) {
  const args = { mode: "validate", root: path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..", "..", ".."), file: null };
  for (let i = 0; i < argv.length; i++) {
    const arg = argv[i];
    if (arg === "--selftest") args.mode = "selftest";
    else if (arg === "--validate") args.mode = "validate";
    else if (arg === "--check") { args.mode = "check"; args.file = argv[++i]; }
    else if (arg === "--root") args.root = path.resolve(argv[++i]);
    else throw new Error(`unknown argument: ${arg}`);
  }
  return args;
}

async function main() {
  let args;
  try {
    args = parseCli(process.argv.slice(2));
  } catch (error) {
    console.error(`inventory: ${error.message}`);
    process.exit(2);
  }
  if (args.mode === "selftest") {
    const result = selfTestInventory();
    console.log(result.ok ? `ok — ${result.detail}` : `FAIL — ${result.detail}`);
    process.exit(result.ok ? 0 : 1);
  }
  if (args.mode === "check") {
    if (!args.file) { console.error("inventory: --check needs a results JSON file"); process.exit(2); }
    const payload = JSON.parse(fs.readFileSync(args.file, "utf8"));
    const surface = discoverSurface(args.root);
    const exemptions = payload.exemptions ?? loadExemptions(args.root);
    const verdict = checkInventory({ surface, exemptions, results: payload.results ?? [], controls: payload.controls ?? [] });
    console.log(JSON.stringify(verdict, null, 2));
    process.exit(verdict.ok ? 0 : 1);
  }
  const report = validateOffline(args.root);
  console.log(JSON.stringify(report, null, 2));
  process.exit(report.ok ? 0 : 1);
}

if (process.argv[1] && path.resolve(process.argv[1]) === path.resolve(fileURLToPath(import.meta.url))) {
  await main();
}
