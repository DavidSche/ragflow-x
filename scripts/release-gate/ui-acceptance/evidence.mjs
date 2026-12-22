// Evidence writer for the UI acceptance suite.
//
// Every run leaves a directory with:
//   results.jsonl    one line per case: id, status, facts, failures, duration
//   requests.jsonl   every /api/v1/ request/response seen in the browser (no headers, no bodies)
//   coverage.json    rendered controls and how each was classified
//   summary.json     machine-readable overall verdict
//   summary.md       the human summary printed by the gate
//   shots/           failure screenshots (and optional per-case screenshots)
import fs from "node:fs";
import path from "node:path";

export const MEASURED_FLOOR = 56;

export function ensureDir(dir) {
  fs.mkdirSync(dir, { recursive: true });
}

export function writeJson(file, value) {
  fs.writeFileSync(file, JSON.stringify(value, null, 2));
}

export function writeJsonl(file, rows) {
  fs.writeFileSync(file, rows.map((row) => JSON.stringify(row)).join("\n") + (rows.length ? "\n" : ""));
}

function formatDuration(ms) {
  return ms < 1000 ? `${ms}ms` : `${(ms / 1000).toFixed(1)}s`;
}

export function buildSummary({
  base,
  servedBundle,
  builtBundle,
  results,
  controls,
  requests,
  failures,
  fixtures,
  startedAt,
  finishedAt,
  inventory,
  partial = false,
}) {
  const counts = { pass: 0, fail: 0, exempted: 0, other: 0 };
  for (const result of results) {
    if (result.status === "pass") counts.pass++;
    else if (result.status === "fail") counts.fail++;
    else if (result.status === "exempted") counts.exempted++;
    else counts.other++;
  }
  const measured = counts.pass + counts.fail;
  const consoleErrors = results.flatMap((result) =>
    (result.consoleErrors ?? []).map((entry) => ({ case: result.id, ...entry })),
  );
  const ok = failures.length === 0 && counts.fail === 0 && counts.other === 0 && (partial || measured >= MEASURED_FLOOR);
  const lines = [];
  lines.push(`# UI acceptance summary`);
  lines.push("");
  lines.push(`- base: ${base}`);
  lines.push(`- served bundle: ${servedBundle ?? "unknown"}`);
  lines.push(`- local build bundle: ${builtBundle ?? "n/a"}`);
  lines.push(`- started: ${startedAt}`);
  lines.push(`- finished: ${finishedAt} (${formatDuration(new Date(finishedAt) - new Date(startedAt))})`);
  lines.push(
    `- cases: ${counts.pass} pass, ${counts.fail} fail, ${counts.exempted} exempted, ${counts.other} other (measured ${measured}, floor ${partial ? "skipped: partial run" : MEASURED_FLOOR}, expected ${inventory?.counts?.expected ?? "?"})`,
  );
  lines.push(
    `- controls: ${controls.observed} rendered, ${controls.covered} covered, ${controls.disabled} disabled, ${controls.exempted} exempted`,
  );
  lines.push(`- api responses observed: ${requests.length}`);
  lines.push(`- verdict: ${ok ? "PASS" : "FAIL"}`);
  if (fixtures) {
    lines.push(`- fixtures: tenant=${fixtures.tenantId ?? "-"} user=${fixtures.viewerUsername ?? "-"} cleanup=${fixtures.cleanup ?? "n/a"}`);
  }
  if (failures.length) {
    lines.push("");
    lines.push("## Failures");
    for (const failure of failures) lines.push(`- ${failure}`);
  }
  const failedCases = results.filter((result) => result.status === "fail");
  if (failedCases.length) {
    lines.push("");
    lines.push("## Failed cases");
    for (const result of failedCases) {
      lines.push(`- \`${result.id}\`: ${result.failures?.join("; ") || "failed"}`);
    }
  }
  const exempted = results.filter((result) => result.status === "exempted");
  if (exempted.length) {
    lines.push("");
    lines.push("## Exempted cases");
    for (const result of exempted) lines.push(`- \`${result.id}\`: ${result.reason ?? "exempted"}`);
  }
  if (consoleErrors.length) {
    lines.push("");
    lines.push("## Console errors (first 20)");
    for (const entry of consoleErrors.slice(0, 20)) lines.push(`- ${entry.case}: ${entry.text}`);
  }
  return { counts, measured, ok, consoleErrors, markdown: lines.join("\n") + "\n" };
}

export function writeEvidence(outdir, payload) {
  ensureDir(outdir);
  ensureDir(path.join(outdir, "shots"));
  writeJsonl(path.join(outdir, "results.jsonl"), payload.results);
  writeJsonl(path.join(outdir, "requests.jsonl"), payload.requests);
  writeJson(path.join(outdir, "coverage.json"), {
    controls: payload.controls.rows,
    counts: {
      observed: payload.controls.observed,
      covered: payload.controls.covered,
      disabled: payload.controls.disabled,
      exempted: payload.controls.exempted,
    },
  });
  writeJson(path.join(outdir, "summary.json"), {
    base: payload.base,
    servedBundle: payload.servedBundle,
    builtBundle: payload.builtBundle,
    startedAt: payload.startedAt,
    finishedAt: payload.finishedAt,
    inventory: payload.inventory,
    counts: payload.summary.counts,
    measured: payload.summary.measured,
    floor: MEASURED_FLOOR,
    ok: payload.summary.ok,
    failures: payload.failures,
    fixtures: payload.fixtures,
    consoleErrors: payload.summary.consoleErrors,
  });
  fs.writeFileSync(path.join(outdir, "summary.md"), payload.summary.markdown);
  return payload.summary;
}
