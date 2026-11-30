// Drive the data-pipeline property panels in a real browser: the ids that used
// to be free text (Parser vision model, Extractor model, Compiler template) must
// now come from a picker, and every picker must stay usable when its catalog is
// empty.
//
// "Empty" is a fact about one deployment, not about the product. This probe
// therefore separates two kinds of assertion:
//
//   * behaviour — the Parser hides its model field until the vision switch is on,
//     the Compiler's dropdown mirrors the engine catalog. Decidable anywhere.
//   * inventory — "this workspace has zero vision models, so the fallback is the
//     live path". Unanswerable without asking: with `RGX_EXPECT_VISION_MODELS`,
//     `RGX_EXPECT_TEMPLATES_MIN` or `RGX_EXPECT_CHAT_MODELS_MIN` set the cell is
//     judged; unset it is reported `unchecked`, which is its own bucket and never
//     a pass.
//
// Creates its own dataflow agent through the API and deletes it at the end.
//
// Usage: node scripts/release-gate/live/ui_dataflow_probe.mjs <outdir>
//        node scripts/release-gate/live/ui_dataflow_probe.mjs --selftest
//
// Environment (never committed): RGX_BASE, RGX_USER, RGX_PASSWORD required;
// the RGX_EXPECT_* vars optional. Exit: 0 all measured PASS, 1 a measured case
// failed, 2 setup problem or too few measurements, 3 stopped mid-run.
import { mkdirSync, writeFileSync } from "node:fs";

const MEASURED_FLOOR = 6;

const env = (...names) => {
  for (const name of names) {
    const value = (process.env[name] || "").trim();
    if (value) return value;
  }
  return "";
};

const EXPECT = {
  visionModels: env("RGX_EXPECT_VISION_MODELS"),
  templatesMin: env("RGX_EXPECT_TEMPLATES_MIN"),
  chatModelsMin: env("RGX_EXPECT_CHAT_MODELS_MIN"),
};

// The judgement, pure and exported to the control case below: an undeclared inventory is
// a measurement that did not happen, and saying "PASS" next to it is how a suite becomes
// a claim about the one machine it was written on.
const decideMin = (actual, declared, variable, label) => {
  if (!declared) {
    return { kind: "unchecked", detail: `${label}=${actual}; no expectation declared, set ${variable} to judge it` };
  }
  const minimum = Number(declared);
  if (!Number.isInteger(minimum)) throw new Error(`${variable}=${JSON.stringify(declared)} is not an integer`);
  return actual >= minimum
    ? { kind: "pass", detail: `${label}=${actual} (>= ${minimum})` }
    : { kind: "fail", detail: `${label}=${actual} (< ${minimum}, declared by ${variable})` };
};

const decideExact = (actual, declared, variable, label) => {
  if (!declared) {
    return { kind: "unchecked", detail: `${label}=${actual}; no expectation declared, set ${variable} to judge it` };
  }
  const exact = Number(declared);
  if (!Number.isInteger(exact)) throw new Error(`${variable}=${JSON.stringify(declared)} is not an integer`);
  return actual === exact
    ? { kind: "pass", detail: `${label}=${actual} (== ${exact})` }
    : { kind: "fail", detail: `${label}=${actual} (!= ${exact}, declared by ${variable})` };
};

const verdictOf = (checks, floor = MEASURED_FLOOR) => {
  const passed = checks.filter((c) => c.kind === "pass").length;
  const failed = checks.filter((c) => c.kind === "fail").length;
  const unchecked = checks.filter((c) => c.kind === "unchecked").length;
  const measured = passed + failed;
  const summary = { passed, failed, unchecked, measured, floor, uncheckedNames: checks.filter((c) => c.kind === "unchecked").map((c) => c.name) };
  if (measured < floor) return { code: 2, summary };
  return { code: failed ? 1 : 0, summary };
};

const selftest = () => {
  const failures = [];
  let cases = 0;
  const expect = (label, got, want) => {
    cases += 1;
    if (JSON.stringify(got) !== JSON.stringify(want)) failures.push(`${label}: got ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
  };
  expect("zero vision models, undeclared", decideExact(0, "", "RGX_EXPECT_VISION_MODELS", "vision_models").kind, "unchecked");
  expect("zero vision models, declared 0", decideExact(0, "0", "RGX_EXPECT_VISION_MODELS", "vision_models").kind, "pass");
  expect("one vision model, declared 0", decideExact(1, "0", "RGX_EXPECT_VISION_MODELS", "vision_models").kind, "fail");
  expect("no templates, undeclared", decideMin(0, "", "RGX_EXPECT_TEMPLATES_MIN", "templates").kind, "unchecked");
  expect("no templates, declared 1", decideMin(0, "1", "RGX_EXPECT_TEMPLATES_MIN", "templates").kind, "fail");
  expect("two templates, declared 1", decideMin(2, "1", "RGX_EXPECT_TEMPLATES_MIN", "templates").kind, "pass");
  const pass = (n) => Array.from({ length: n }, (_, i) => ({ name: `p${i}`, kind: "pass" }));
  const gapsOf = (n) => Array.from({ length: n }, (_, i) => ({ name: `g${i}`, kind: "unchecked" }));
  const v1 = verdictOf([{ name: "a", kind: "pass" }, ...gapsOf(1)]);
  expect("two unchecked do not make a pass", [v1.code, v1.summary.measured, v1.summary.unchecked], [2, 1, 1]);
  const v2 = verdictOf([...pass(7), { name: "f", kind: "fail" }, ...gapsOf(8)]);
  expect("a failure survives a pile of gaps", [v2.code, v2.summary.failed], [1, 1]);
  const v3 = verdictOf([...pass(8), ...gapsOf(4)]);
  expect("enough measurements, gaps reported", [v3.code, v3.summary.passed, v3.summary.unchecked], [0, 8, 4]);
  for (const line of failures) console.log("SELFTEST FAIL " + line);
  console.log(`ui_dataflow_probe selftest: ${cases - failures.length}/${cases} cases`);
  return failures.length ? 1 : 0;
};

if (process.argv.includes("--selftest")) {
  process.exit(selftest());
}

const { createRequire } = await import("node:module");
const { fileURLToPath } = await import("node:url");
// The repo root is three levels up from scripts/release-gate/live/ — resolving it from
// this file's own location is what lets the suite live in the repo instead of in `tmp/`.
const require = createRequire(fileURLToPath(new URL("../../../web/package.json", import.meta.url)));
const { chromium } = require("playwright");

const missing = [
  ["RGX_BASE", env("RGX_BASE")],
  ["RGX_USER", env("RGX_USER")],
  ["RGX_PASSWORD", env("RGX_PASSWORD")],
].filter(([, value]) => !value).map(([name]) => name);
if (missing.length) {
  console.error(`ui_dataflow_probe: missing ${missing.join(", ")} — this suite holds no host and no credential, so a run without them is a setup problem (exit 2), not a verdict`);
  process.exit(2);
}

const BASE = env("RGX_BASE");
const USER = env("RGX_USER");
const PASSWORD = env("RGX_PASSWORD");
const OUTDIR = process.argv[2] || "tmp/ui-dataflow";
mkdirSync(OUTDIR, { recursive: true });

const report = { base: BASE, checks: [], consoleErrors: [], expect: { ...EXPECT } };
const check = (name, ok, detail) => {
  report.checks.push({ name, kind: ok ? "pass" : "fail", detail });
  console.log(`${ok ? "PASS" : "FAIL"}  ${name}${detail ? "  — " + String(detail).slice(0, 300) : ""}`);
};

// A measurement that did not happen. Own word, own bucket: "12/12 PASS" over a run where
// three cells were never measured is the failure mode this exists to prevent.
const gap = (name, why) => {
  report.checks.push({ name, kind: "unchecked", detail: why });
  console.log(`UNCHECKED  ${name}  — ${String(why).slice(0, 300)}`);
};

const api = async (method, path, body, token) => {
  const res = await fetch(BASE + path, {
    method,
    headers: { "Content-Type": "application/json", ...(token ? { Authorization: "Bearer " + token } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  return { status: res.status, body: await res.json().catch(() => ({})) };
};

const token = (await api("POST", "/api/v1/auth/login", { username: USER, password: PASSWORD })).body?.data?.token;
if (!token) throw new Error("login failed");
const options = (await api("GET", "/api/v1/agents/authoring-options", undefined, token)).body?.data ?? {};
const templates = options.compilation_templates || [];
const chatModels = options.models?.chat || [];
const visionModels = options.vision_models || [];
const apply = (name, decision) => {
  if (decision.kind === "unchecked") gap(name, decision.detail);
  else check(name, decision.kind === "pass", decision.detail);
};
apply("the workspace exposes enough compilation templates to bind one",
  decideMin(templates.length, EXPECT.templatesMin, "RGX_EXPECT_TEMPLATES_MIN", "templates"));
apply("the workspace exposes enough chat models for the Extractor",
  decideMin(chatModels.length, EXPECT.chatModelsMin, "RGX_EXPECT_CHAT_MODELS_MIN", "chat_models"));
apply("the vision model inventory matches the declaration",
  decideExact(visionModels.length, EXPECT.visionModels, "RGX_EXPECT_VISION_MODELS", "vision_models"));

// File → Parser → TokenChunker → Extractor → Compiler → Tokenizer, all links at
// the component level (that is what the engine walks) plus the graph mirror.
const node = (component, params, up = [], down = []) => {
  const obj = { component_name: component, params };
  if (up.length) obj.upstream = up;
  if (down.length) obj.downstream = down;
  return obj;
};
const components = {
    file: node("File", {}, [], ["parser"]),
    parser: node(
      "Parser",
      {
        pdf: { parse_method: "deepdoc", output_format: "json" },
        image: { ocr_enabled: true },
        enable_vision_enhancement: false,
        vlm: { llm_id: "" },
      },
      ["file"],
      ["chunk"],
    ),
    chunk: node(
      "TokenChunker",
      { delimiter_mode: "delimiter", chunk_token_size: 512, overlapped_percent: 0, delimiters: ["\n"] },
      ["parser"],
      ["extract"],
    ),
    extract: node(
      "Extractor",
      { llm_id: "", keywords: { enabled: false, top_n: 3 }, questions: { enabled: false, top_n: 3 },
        tags: { enabled: false, top_n: 3 } },
      ["chunk"],
      ["compile"],
    ),
    compile: node("Compiler", { compilation_template_id: templates[0]?.id || "", subtask_prompt: "" },
      ["extract"], ["index"]),
    index: node("Tokenizer", { search_method: ["embedding", "full_text"], fields: "text", filename_embd_weight: 0.1 },
      ["compile"]),
};

const dsl = {
  components,
  graph: {
    nodes: [
      ["file", "File"],
      ["parser", "Parser"],
      ["chunk", "TokenChunker"],
      ["extract", "Extractor"],
      ["compile", "Compiler"],
      ["index", "Tokenizer"],
    ].map(([id, label]) => ({ id, data: { label, form: components[id].params } })),
    edges: [
      { source: "file", target: "parser" },
      { source: "parser", target: "chunk" },
      { source: "chunk", target: "extract" },
      { source: "extract", target: "compile" },
      { source: "compile", target: "index" },
    ],
  },
};

let agentId = null;
const cleanup = async () => {
  if (!agentId) return;
  await api("DELETE", `/api/v1/agents/${agentId}`, undefined, token);
  const { status } = await api("GET", `/api/v1/agents/${agentId}/detail`, undefined, token);
  check("the temporary pipeline agent is gone", status === 404, `status=${status}`);
};
process.on("uncaughtException", async (err) => {
  console.error(err);
  await cleanup();
  process.exit(1);
});

const created = await api("POST", "/api/v1/agents", {
  title: `ui-dataflow-${Date.now()}`, release: false, dsl, canvas_category: "dataflow_canvas",
}, token);
agentId = created.body?.data?.id ?? null;
check("a runnable pipeline saves as a draft", created.status === 200 && !!agentId, `status=${created.status}`);

const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 1680, height: 1000 }, deviceScaleFactor: 2, locale: "zh-CN" });
const page = await ctx.newPage();
page.on("console", (m) => {
  if (m.type() === "error") report.consoleErrors.push(m.text().slice(0, 300));
});

await page.goto(BASE + "/#/login", { waitUntil: "networkidle" });
await page.fill('input[name="username"]', USER);
await page.fill('input[name="password"]', PASSWORD);
await page.click('button:has-text("登录")');
await page.waitForTimeout(2500);

// The editor lives inside the 配置 tab; canvas/JSON switch inside that.
await page.goto(`${BASE}/#/agents/${agentId}/show`, { waitUntil: "networkidle" });
const configTab = page.getByRole("tab", { name: "配置" });
if (await configTab.isVisible().catch(() => false)) {
  await configTab.click();
  await page.waitForTimeout(800);
}
await page.waitForSelector(".react-flow__node", { timeout: 30000 });
await page.waitForTimeout(1500);

// A hand-written DSL arrives with every node stacked at the origin, so a click
// lands on whichever node is on top. "自动布局" spreads them out first; the panel
// title then has to name the node we asked for, otherwise the assertion below
// would silently read the wrong form.
await page.getByRole("button", { name: "自动布局" }).click();
await page.waitForTimeout(1500);

const selectNode = async (label) => {
  const target = page.locator(`.react-flow__node:has-text("${label}")`).first();
  await target.click({ force: true });
  await page.waitForTimeout(1200);
  const selected = await page.locator(".react-flow__node.selected").innerText().catch(() => "");
  check(`the ${label} node is the selected one`, selected.includes(label), `selected=${selected.trim()}`);
};
const panelText = async () => (await page.locator(".react-flow").locator("xpath=..").innerText().catch(() => "")) || "";

// ── Parser: the vision switch + its model field (empty catalog → text input) ─
await selectNode("Parser");
let body = await page.locator("body").innerText();
check("the Parser panel shows the vision enhancement switch", /视觉增强/.test(body),
  (body.split(String.fromCharCode(10)).find((l) => /视觉增强/.test(l)) || "").slice(0, 120));
check("the Parser keeps the image OCR switch", /本地 OCR/.test(body), "");
check(
  "the vision model field is hidden while the switch is off",
  (await page.getByTestId("pipeline-model-input-vlm.llm_id").count()) === 0 &&
    (await page.getByTestId("pipeline-model-select-vlm.llm_id").count()) === 0,
  "",
);
await page.getByLabel("视觉增强").click();
// The picker mounts with the switch and reports `picker_loading` until the
// (already cached) options resolve — give it a beat before counting test ids.
await page.waitForTimeout(2000);
const visionFallback = await page.getByTestId("pipeline-model-input-vlm.llm_id").count();
const visionSelect = await page.getByTestId("pipeline-model-select-vlm.llm_id").count();
if (visionModels.length > 0) {
  // Catalog present: the field must be a dropdown fed by the engine, and it must name
  // the model the API just declared. "A field exists" and "the field knows the model"
  // are different claims — on 2026-11-30 this deployment went from no catalog at all
  // to one real image2text model, so the branch had never been measured here.
  check("the vision model field is a dropdown once the catalog has a model",
    visionSelect === 1, `selects=${visionSelect} inputs=${visionFallback}`);
  if (visionSelect === 1) {
    const opts = await page.getByTestId("pipeline-model-select-vlm.llm_id").locator("option").allInnerTexts();
    check("the vision dropdown lists the model the API declared",
      opts.some((o) => o.includes(visionModels[0].name)),
      `want=${visionModels[0].name} options=${opts.join("|")}`);
  } else {
    gap("the vision dropdown lists the model the API declared", "the field is not a dropdown, see above");
  }
} else {
  check(
    "switching vision on reveals a model field that works without a catalog",
    visionFallback === 1 || visionSelect === 1,
    `inputs=${visionFallback} selects=${visionSelect}`,
  );
  check(
    "the empty vision catalog is explained instead of an empty dropdown",
    visionSelect === 1 || /没有 image2text/.test(await page.locator("body").innerText()),
    "",
  );
}
await page.screenshot({ path: `${OUTDIR}/01-parser-panel.png`, fullPage: true });

// ── Extractor: a real chat-model dropdown ────────────────────────────────────
await selectNode("Extractor");
const extractSelect = await page.getByTestId("pipeline-model-select-llm_id").count();
const extractInput = await page.getByTestId("pipeline-model-input-llm_id").count();
check("the Extractor offers a chat model dropdown", extractSelect > 0, `selects=${extractSelect} inputs=${extractInput}`);
if (extractSelect > 0) {
  const count = await page.getByTestId("pipeline-model-select-llm_id").locator("option").count();
  check("the Extractor dropdown has options", count > 1, `${count} options`);
}
body = await page.locator("body").innerText();
check("the Extractor exposes the keyword/question/tag switches", /抽取关键词/.test(body) && /抽取问题/.test(body), "");
await page.screenshot({ path: `${OUTDIR}/02-extractor-panel.png`, fullPage: true });

// ── Compiler: templates + groups, both from the engine ───────────────────────
await selectNode("Compiler");
const templateSelect = await page.getByTestId("compiler-template-select").count();
check("the Compiler lists compilation templates", templateSelect > 0, `selects=${templateSelect}`);
if (templateSelect > 0) {
  const count = await page.getByTestId("compiler-template-select").locator("option").count();
  check("the template dropdown mirrors the engine catalog", count >= templates.length, `${count} options`);
  const chosen = await page.getByTestId("compiler-template-select").inputValue();
  check("the stored template id stays selected", chosen === (templates[0]?.id || ""), `value=${chosen}`);
}
const groupSelect = await page.getByTestId("compiler-template-group-select").count();
check("the Compiler lists template groups too", groupSelect > 0, `selects=${groupSelect}`);
await page.screenshot({ path: `${OUTDIR}/03-compiler-panel.png`, fullPage: true });

// ── Tokenizer: defaults are already a runnable retrieval mode ───────────────
await selectNode("Tokenizer");
body = await page.locator("body").innerText();
check("the Tokenizer shows its retrieval-mode field", /检索方式/.test(body) && /向量检索/.test(body), "");
await page.screenshot({ path: `${OUTDIR}/04-tokenizer-panel.png`, fullPage: true });

// ── the findings panel is quiet for this pipeline ───────────────────────────
const errors = await page.getByTestId("agent-validation-error").count();
check("no blocking findings are reported for the seeded pipeline", errors === 0, `errors=${errors}`);

await browser.close();
await cleanup();
report.consoleErrors = report.consoleErrors.filter((t) => !/favicon|ResizeObserver/i.test(t));
check("no console errors", report.consoleErrors.length === 0, report.consoleErrors.join(" | "));
writeFileSync(`${OUTDIR}/summary.json`, JSON.stringify(report, null, 2));
const { code, summary } = verdictOf(report.checks);
report.summary = summary;
console.log(
  `\n${summary.passed}/${summary.measured} measured PASS ` +
  `(${summary.unchecked} unchecked, floor ${summary.floor}) — evidence in ${OUTDIR}`
);
if (summary.unchecked) console.log("  unchecked: " + summary.uncheckedNames.join("; "));
for (const c of report.checks.filter((x) => x.kind === "fail")) console.log(`  failed: ${c.name} — ${c.detail}`);
if (code === 2) {
  console.log(`  measured ${summary.measured} case(s), below the floor of ${summary.floor}: this run did not measure enough to be called a pass`);
}
process.exit(code);
