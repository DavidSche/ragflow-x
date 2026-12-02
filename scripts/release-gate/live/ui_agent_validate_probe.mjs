// Drive the save/publish gate in a real browser: a canvas that cannot run must
// show findings and be refused, while a runnable one saves clean and answers.
//
// Creates its own agents through the API and deletes them at the end.
//
// Usage: node scripts/release-gate/live/ui_agent_validate_probe.mjs <outdir>
//
// Environment (never committed): RGX_BASE, RGX_USER, RGX_PASSWORD required.
// RGX_ENGINE / RGX_ENGINE_KEY are optional: without them the probe can still
// prove "a knowledge base is selected", but it cannot prove the engine can
// actually embed and read it, so it says which of the two it measured instead
// of quietly claiming the stronger one.
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { mkdirSync, writeFileSync } from "node:fs";
const require = createRequire(fileURLToPath(new URL("../../../web/package.json", import.meta.url)));
const { chromium } = require("playwright");

const env = (...names) => {
  for (const name of names) {
    const value = (process.env[name] || "").trim();
    if (value) return value;
  }
  return "";
};

const BASE = env("RGX_BASE", "RGX_VERIFY_BASE").replace(/\/+$/, "");
const OUTDIR = process.argv[2] || "tmp/ui-agent-validate";
const QUESTION = process.env.QUESTION || "山东省生产经营单位安全生产主体责任有哪些要求？";
mkdirSync(OUTDIR, { recursive: true });

const NEWLINE = String.fromCharCode(10);
const report = { base: BASE, checks: [], consoleErrors: [] };
const check = (name, ok, detail) => {
  report.checks.push({ name, ok, detail });
  console.log(`${ok ? "PASS" : "FAIL"}  ${name}${detail ? "  — " + String(detail).slice(0, 400) : ""}`);
};

// ---- API helpers ---------------------------------------------------------
const api = async (method, path, body, token) => {
  const res = await fetch(BASE + path, {
    method,
    headers: { "Content-Type": "application/json", ...(token ? { Authorization: "Bearer " + token } : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  return { status: res.status, body: await res.json().catch(() => ({})) };
};

// Credentials come from the same env the gate hands every other live suite. The
// probe used to carry a fallback password and a LAN literal, which meant its
// reading depended on the test deployment never rotating its admin password and
// on the probe living on one person's disk.
const USER = env("RGX_USER", "RGX_VERIFY_USER");
const PASSWORD = env("RGX_PASSWORD", "RGX_VERIFY_PASSWORD");
const missing = [["RGX_BASE", BASE], ["RGX_USER", USER], ["RGX_PASSWORD", PASSWORD]]
  .filter(([, value]) => !value)
  .map(([name]) => name);
if (missing.length) {
  console.error(`agent-validate-ui: ${missing.join(" / ")} required`);
  process.exit(2);
}
const token = (await api("POST", "/api/v1/auth/login", { username: USER, password: PASSWORD })).body?.data?.token;
if (!token) throw new Error("login failed");

const created = [];
const cleanup = async () => {
  for (const id of created) await api("DELETE", `/api/v1/agents/${id}`, undefined, token);
  const leftovers = [];
  for (const id of created) {
    const { status } = await api("GET", `/api/v1/agents/${id}/detail`, undefined, token);
    if (status !== 404) leftovers.push([id, status]);
  }
  check("temporary agents are gone", leftovers.length === 0, JSON.stringify(leftovers));
};
process.on("uncaughtException", async (err) => {
  console.error(err);
  await cleanup();
  process.exit(1);
});

const options = (await api("GET", "/api/v1/agents/authoring-options", undefined, token)).body?.data ?? {};
const chat = (options.models?.chat || [])[0];
const model = `${chat.name}@${chat.instance_name || ""}@${chat.provider_name || ""}`.replace("@@", "@");
// Only a library the engine can actually embed and read is worth wiring into a
// smoke canvas: a bare-uuid embedding model makes retrieval fail on its own.
const ENGINE = env("RGX_ENGINE");
const engineKey = env("RGX_ENGINE_KEY");
const canJudgeEngine = Boolean(ENGINE && engineKey);
const usable = new Set();
if (canJudgeEngine) {
  try {
    const res = await fetch(`${ENGINE}/api/v1/datasets`, { headers: { Authorization: "Bearer " + engineKey } });
    for (const d of (await res.json()).data || []) {
      if ((d.embedding_model || "").includes("@") && (d.document_count || 0) > 0) usable.add(d.id);
    }
  } catch {
    /* fall back to whatever the picker offers */
  }
}
const datasets = (options.datasets || [])
  .filter((d) => usable.has(d.ragflow_dataset_id) && !(d.name || "").startsWith("drill-kb"))
  .sort((a, b) => {
    const pref = (d) => (d.name || "").includes("安全生产法规") ? 0 : 1;
    return pref(a) - pref(b) || (b.document_count || 0) - (a.document_count || 0);
  });
const dataset = (datasets[0] || (options.datasets || [])[0])?.ragflow_dataset_id;
if (canJudgeEngine) {
  check("a runnable knowledge base is available", dataset !== undefined && usable.has(dataset), dataset);
} else {
  // No engine credentials: the weaker fact is the only one this run can stand
  // behind, and its name says so.
  check("a knowledge base is selected", dataset !== undefined, `${dataset} (engine not asked: RGX_ENGINE / RGX_ENGINE_KEY unset)`);
}

const canvas = ({ kb, llm, prompt }) => ({
  components: {
    begin: { obj: { component_name: "Begin", params: {} } },
    "node-a01b2d6fc27a": {
      obj: { component_name: "Retrieval", params: { kb_ids: [kb], top_n: 6, similarity_threshold: 0.2 } },
    },
    "node-c5b4d7237ffb": {
      obj: {
        component_name: "Generate",
        params: { llm_id: llm, max_tokens: 2048, temperature: 0.1, prompt },
      },
    },
    "node-b5dd407ff4d5": { obj: { component_name: "Answer", params: {} } },
  },
  graph: {
    nodes: [
      { id: "begin", data: { label: "Begin" } },
      { id: "node-a01b2d6fc27a", data: { label: "Knowledge" } },
      { id: "node-c5b4d7237ffb", data: { label: "Generate" } },
      { id: "node-b5dd407ff4d5", data: { label: "Answer" } },
    ],
    edges: [
      { source: "begin", target: "node-a01b2d6fc27a" },
      { source: "node-a01b2d6fc27a", target: "node-c5b4d7237ffb" },
      { source: "node-c5b4d7237ffb", target: "node-b5dd407ff4d5" },
    ],
  },
});

// A canvas the engine would refuse: no knowledge base, no model, tiny budget.
const broken = canvas({ kb: "", llm: "", prompt: "" });
// The same palette, complete. Links live at the component level, like the editor.
const good = canvas({ kb: dataset, llm: model, prompt: "根据资料回答：{sys.query}" });
for (const [id, up, down] of [
  ["begin", [], ["node-a01b2d6fc27a"]],
  ["node-a01b2d6fc27a", ["begin"], ["node-c5b4d7237ffb"]],
  ["node-c5b4d7237ffb", ["node-a01b2d6fc27a"], ["node-b5dd407ff4d5"]],
  ["node-b5dd407ff4d5", ["node-c5b4d7237ffb"], []],
]) {
  good.components[id].upstream = up;
  good.components[id].downstream = down;
}

const makeAgent = async (title, dsl, release) => {
  const { status, body } = await api("POST", "/api/v1/agents", { title, release, dsl, canvas_category: "agent_canvas" }, token);
  if (body?.data?.id) created.push(body.data.id);
  return { status, body, id: body?.data?.id };
};

// The editor lives in the 配置 tab; the canvas/JSON switch inside it. Navigating
// while the 对话运行 tab is open leaves the editor unmounted.
const openCanvas = async (agentId) => {
  await page.goto(`${BASE}/#/agents/${agentId}/show`, { waitUntil: "networkidle" });
  const configTab = page.getByRole("tab", { name: "配置" });
  if (await configTab.isVisible().catch(() => false)) {
    await configTab.click();
    await page.waitForTimeout(800);
  }
  const canvasSwitch = page.getByRole("button", { name: "画布", exact: true });
  if (await canvasSwitch.isVisible().catch(() => false)) {
    await canvasSwitch.click();
    await page.waitForTimeout(800);
  }
  await page.waitForSelector(".react-flow__node", { timeout: 60000 });
  await page.waitForTimeout(1200);
};
const brokenAgent = await makeAgent(`ui-gate-broken-${Date.now()}`, broken, false);
check("a broken canvas saves as a draft", brokenAgent.status === 200 && !!brokenAgent.id, brokenAgent.status);
const goodAgent = await makeAgent(`ui-gate-good-${Date.now()}`, good, true);
check("a runnable canvas releases", goodAgent.status === 200 && !!goodAgent.id, goodAgent.status);

// ---- browser -------------------------------------------------------------
const browser = await chromium.launch();
const ctx = await browser.newContext({ viewport: { width: 1600, height: 950 }, deviceScaleFactor: 2, locale: "zh-CN" });
const page = await ctx.newPage();
page.on("console", (m) => {
  if (m.type() === "error") report.consoleErrors.push(m.text().slice(0, 300));
});

await page.goto(BASE + "/#/login", { waitUntil: "networkidle" });
await page.fill('input[name="username"]', USER);
await page.fill('input[name="password"]', PASSWORD);
await page.click('button:has-text("登录")');
await page.waitForTimeout(2500);

// ---- 1. the runnable canvas saves with no findings, and answers with chips ---
await page.goto(`${BASE}/#/agents/${goodAgent.id}/show`, { waitUntil: "networkidle" });
await page.waitForSelector(".react-flow__node", { timeout: 60000 });
await page.waitForTimeout(1200);
await page.getByRole("button", { name: "JSON", exact: true }).click();
await page.waitForTimeout(400);
await page.getByRole("button", { name: "保存", exact: true }).click();
await page.waitForTimeout(2500);
const goodErrors = await page.getByTestId("agent-validation-error").count();
const goodBody = await page.locator("body").innerText();
check(
  "a runnable canvas saves with no findings and no refusal",
  goodErrors === 0 && !/无法运行|请按提示修改/.test(goodBody),
  `errors=${goodErrors}`,
);
await page.screenshot({ path: `${OUTDIR}/01-good-saved.png`, fullPage: true });

await page.getByRole("tab", { name: "对话运行" }).click().catch(async () => {
  await page.locator("text=对话运行").first().click();
});
await page.waitForTimeout(1500);
const sessionSelect = page.locator("select").first();
const optionCount = await sessionSelect.locator("option").count();
if (optionCount <= 1) {
  await page.getByRole("button", { name: "新建会话" }).click();
  await page.waitForTimeout(2000);
}
const values = await page.locator("select").first().locator("option").evaluateAll((os) => os.map((o) => o.value).filter(Boolean));
if (values.length) await page.locator("select").first().selectOption(values[0]);
await page.waitForTimeout(500);
await page.fill('input[placeholder="输入问题"]', QUESTION);
await page.getByRole("button", { name: "发送" }).click();

const deadline = Date.now() + 180000;
let answerText = "";
while (Date.now() < deadline) {
  await page.waitForTimeout(4000);
  answerText = await page.locator("main").first().innerText();
  if (answerText.length > 120 && /\[ID:|引用|结论/.test(answerText)) break;
  if (/50289|NodeRunError/.test(answerText)) break;
}
check("the chat produced an answer", answerText.length > 120 && !/50289|NodeRunError/.test(answerText), answerText.slice(-200));
// Inline citation pills belong to the 对话中心 renderer (AnswerMarkdown), which
// unit tests cover; what this probe proves is that the run tab renders the
// engine's answer text rather than a node error.
check("the answer is not an engine node error", !/unknown component|does not support empty value/.test(answerText), "");
await page.screenshot({ path: `${OUTDIR}/02-chat.png`, fullPage: true });

// ---- 2. a broken canvas shows the findings and cannot publish --------------
await openCanvas(brokenAgent.id);
await page.getByRole("button", { name: "JSON", exact: true }).click();
await page.waitForTimeout(400);
await page.locator('textarea[class*="resize-none"]').fill(JSON.stringify(broken, null, 2));
await page.getByRole("button", { name: "保存", exact: true }).click();
await page.waitForTimeout(2500);

const panel = page.getByTestId("agent-validation-panel");
const panelVisible = await panel.isVisible().catch(() => false);
check("saving shows the validation panel", panelVisible, panelVisible ? "" : "panel missing");
const errorTexts = panelVisible ? await page.getByTestId("agent-validation-error").allInnerTexts() : [];
check(
  "the panel names the blocking problems",
  errorTexts.length >= 2 && errorTexts.some((t) => /知识库|knowledge/i.test(t)),
  errorTexts.join(" | ").slice(0, 300),
);
const fixTexts = panelVisible ? await page.getByTestId("agent-validation-fix").allInnerTexts() : [];
check("the panel lists what the boundary repaired", fixTexts.length >= 2, `${fixTexts.length} fixes`);
await page.screenshot({ path: `${OUTDIR}/03-validation-panel.png`, fullPage: true });

await page.getByRole("button", { name: /发布/ }).first().click();
await page.waitForTimeout(2500);
const bodyText = await page.locator("body").innerText();
check(
  "publishing a broken canvas is refused",
  /无法运行|请按提示修改/.test(bodyText),
  (bodyText.split(NEWLINE).find((l) => /无法运行|请按提示修改/.test(l)) || "").slice(0, 200),
);
await page.screenshot({ path: `${OUTDIR}/04-publish-blocked.png`, fullPage: true });



await browser.close();
await cleanup();

report.ok = report.checks.every((c) => c.ok);
writeFileSync(`${OUTDIR}/report.json`, JSON.stringify(report, null, 2));
console.log("\nRESULT: " + (report.ok ? "PASS" : "FAIL"));
process.exit(report.ok ? 0 : 1);
