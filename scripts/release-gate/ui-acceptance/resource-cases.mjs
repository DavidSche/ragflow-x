// Generic L1 case builders for resource list/show/create surfaces.
import {
  openRoute,
  mainText,
  normalizeText,
  findResponses,
  responseJson,
  unwrapEnvelope,
} from "./harness.mjs";

export function primaryPath(session, paths, method = "GET") {
  const patterns = Array.isArray(paths) ? paths : [paths];
  for (const path of patterns) {
    const found = findResponses(session, (record) => record.method === method && record.path === path && record.status >= 200 && record.status < 300);
    if (found.length) return found[found.length - 1];
  }
  return null;
}

export function anyPath(session, predicate) {
  return (session.capture.responses ?? []).filter((record) => predicate(record));
}

export function missingPath(session, path) {
  return !(session.capture.responses ?? []).some((record) => record.path === path && record.status >= 200 && record.status < 300);
}

export function missingRequiredApis(session, templates, fixtures) {
  const missing = [];
  for (const template of templates) {
    const path = typeof template === "function" ? template(fixtures) : template;
    if (missingPath(session, path)) missing.push(path);
  }
  return missing;
}

export async function listRowOracle(session, record, rowFields) {
  const body = unwrapEnvelope(await responseJson(record));
  let items = null;
  let total = null;
  if (Array.isArray(body)) {
    items = body;
    total = body.length;
  } else if (body && typeof body === "object") {
    if (Array.isArray(body.items)) items = body.items;
    else if (Array.isArray(body.data)) items = body.data;
    if (typeof body.total === "number") total = body.total;
    else if (items) total = items.length;
  }
  const values = [];
  for (const item of (items ?? []).slice(0, 5)) {
    for (const field of rowFields ?? []) {
      const value = item?.[field];
      if (typeof value === "string" && value.trim()) values.push(value.trim());
    }
  }
  return { items: items ?? [], total: total ?? 0, values };
}

export function makeListCase(name, spec) {
  const list = spec.list;
  return {
    id: `resource.${name}.list`,
    domain: spec.domain,
    conditional: spec.conditional,
    session: "admin",
    route: `/${name}`,
    screenshot: ["datasets", "tenants", "knowledge-freshness", "asset-governance"].includes(name),
    async run(ctx, session) {
      const route = await openRoute(session, `/${name}`);
      const text = normalizeText(await mainText(session));
      const failures = [];
      const facts = { route, hash: await session.page.evaluate(() => location.hash).catch(() => "") };
      if (!text || text.length < 8) failures.push(`blank main content on /${name}`);
      for (const marker of list.markers ?? []) {
        if (!text.includes(marker)) failures.push(`missing marker "${marker}" on /${name}`);
      }
      for (const title of list.titles ?? []) {
        if (!text.includes(title)) failures.push(`missing title "${title}" on /${name}`);
      }
      if (!list.titles && !list.markers) failures.push(`spec for ${name}.list has no markers or titles`);

      if (!list.noApi) {
        if (!list.api) {
          failures.push(`spec for ${name}.list has no primary api`);
        } else {
          const record = primaryPath(session, [list.api, ...(list.apiAlso ?? [])]);
          if (!record) {
            failures.push(`no 2xx GET ${list.api} observed while loading /${name}`);
          } else {
            facts.api = `${list.api} ${record.status}`;
            const oracle = await listRowOracle(session, record, list.rowFields);
            facts.total = oracle.total;
            if (list.countCheck) {
              if (oracle.total > 0) {
                const rows = await session.page.locator("main table tbody tr").count().catch(() => 0);
                if (rows < 1) failures.push(`API reports ${oracle.total} rows but no table rows rendered on /${name}`);
                if (oracle.values.length && !oracle.values.some((value) => text.includes(value))) {
                  failures.push(`API row value not visible in DOM on /${name}: ${oracle.values.slice(0, 3).join(", ")}`);
                }
                const footer = `共 ${oracle.total} 行`;
                if (!text.includes(footer)) {
                  failures.push(`pagination total "${footer}" not visible on /${name}`);
                }
              } else if (list.emptyText && !text.includes(list.emptyText)) {
                failures.push(`empty list missing "${list.emptyText}" on /${name}`);
              }
            } else if (list.emptyText && oracle.total === 0) {
              if (!text.includes(list.emptyText)) failures.push(`empty list missing "${list.emptyText}" on /${name}`);
            }
            for (const extra of list.apiAlso ?? []) {
              if (!primaryPath(session, [extra])) failures.push(`no 2xx GET ${extra} observed while loading /${name}`);
            }
          }
        }
      }
      if (list.emptyText && !text.includes(list.emptyText) && (facts.total === 0 || facts.total === undefined)) {
        // For pages whose API is not the row source (e.g. aliases), the empty
        // copy is still required by the spec.
        if (list.emptyRequired !== false && (spec.list.api === undefined || facts.total === 0)) {
          if (!failures.some((f) => f.includes(list.emptyText))) failures.push(`missing empty copy "${list.emptyText}" on /${name}`);
        }
      }
      return { route, facts, failures };
    },
  };
}

export function makeCreateCase(name, spec) {
  const create = spec.create;
  return {
    id: `resource.${name}.create`,
    domain: spec.domain,
    conditional: spec.conditional,
    session: "admin",
    route: `/${name}/create`,
    async run(ctx, session) {
      const route = await openRoute(session, `/${name}/create`);
      const text = normalizeText(await mainText(session));
      const failures = [];
      const facts = { route, hash: await session.page.evaluate(() => location.hash).catch(() => "") };
      if (!text || text.length < 4) failures.push(`blank create page on /${name}/create`);
      for (const field of create.fields ?? []) {
        if (!text.includes(field)) failures.push(`create form missing field label "${field}" on /${name}/create`);
      }
      const controls = await session.page.locator("main input, main textarea, main select").count().catch(() => 0);
      facts.formControls = controls;
      if (controls < 1) failures.push(`create form has no input controls on /${name}/create`);
      const submitText = await session.page
        .locator("main button")
        .allInnerTexts()
        .catch(() => []);
      const joined = normalizeText(submitText.join(" | "));
      const matchedSubmit = (create.submitMarkers ?? []).some((marker) => joined.includes(marker));
      if ((create.submitMarkers ?? []).length && !matchedSubmit) {
        failures.push(`create page buttons missing any of [${create.submitMarkers.join(", ")}]: got ${joined}`);
      }
      if (create.noEnglishCreate) {
        const headings = normalizeText(
          (await session.page.locator("main h1, main h2, main h3").allInnerTexts().catch(() => [])).join(" | "),
        );
        facts.headings = headings;
        if (/\bCreate\b/.test(headings)) failures.push(`untranslated create heading: ${headings}`);
      }
      return { route, facts, failures };
    },
  };
}

export function makeShowCase(name, spec) {
  const show = spec.show;
  return {
    id: `resource.${name}.show`,
    domain: spec.domain,
    conditional: spec.conditional,
    session: "admin",
    allowHttpErrors: show.allowAllHttpErrors || show.missingId ? true : undefined,
    // A missing-id show case deliberately opens a record that does not exist:
    // the browser logs the expected 404 response and the backend not-found
    // trace line. Anything else (React errors, unexpected failures) still fails.
    allowConsole:
      show.allowConsole ??
      (show.allowAllHttpErrors || show.missingId
        ? [/Failed to load resource/, /404:/, /40330:/, /not found/i]
        : undefined),
    async run(ctx, session) {
      let routePath;
      if (show.fixture === "dataset") {
        routePath = `/datasets/${ctx.fixtures.datasetId}/show`;
      } else if (show.fixture === "logicalDocument") {
        routePath = `/logical-documents/${ctx.fixtures.logicalDocumentId}/show`;
      } else {
        routePath = `/${name}/__ui_accept_missing__/show`;
      }
      const route = await openRoute(session, routePath);
      const text = normalizeText(await mainText(session));
      const failures = [];
      const facts = { route, hash: await session.page.evaluate(() => location.hash).catch(() => "") };
      if (!text || text.length < 6) failures.push(`blank show page on ${routePath}`);
      for (const marker of show.markers ?? []) {
        if (!text.includes(marker)) failures.push(`show page missing marker "${marker}" on ${routePath}`);
      }
      const anyMarkers = show.anyMarkers ?? [];
      if (anyMarkers.length && !anyMarkers.some((marker) => text.includes(marker))) {
        failures.push(`show page missing any of [${anyMarkers.join(", ")}] on ${routePath}`);
      }
      if (show.missingId && show.redirectHash && !String(facts.hash).startsWith(show.redirectHash)) {
        failures.push(`missing-id show did not redirect to ${show.redirectHash} on ${routePath}: ${facts.hash}`);
      }
      if (show.missingId && show.missingApi) {
        const expectedStatus = show.missingStatus ?? 404;
        const seen = findResponses(
          session,
          (record) => record.method === "GET" && record.path === show.missingApi && record.status === expectedStatus,
        );
        facts.missingApi = `${show.missingApi} ${seen.length ? expectedStatus : "not observed"}`;
        if (!seen.length) failures.push(`missing-id show did not observe ${expectedStatus} GET ${show.missingApi}`);
      }
      if (show.fixture && !show.allowAllHttpErrors) {
        if (!show.markers?.length) failures.push(`fixture show spec ${name} has no markers`);
        for (const bad of show.forbidMarkers ?? []) {
          if (text.includes(bad)) failures.push(`show page rendered error banner "${bad}" on ${routePath}`);
        }
        const missing = missingRequiredApis(session, show.requiredApis ?? [], ctx.fixtures);
        if (missing.length) failures.push(`show page did not observe 2xx for: ${missing.join(", ")}`);
        // Fixture show pages must not have any 4xx/5xx in their own journey;
        // the generic runner health check is the primary gate, this names it.
        const badResponses = (session.capture.responses ?? []).filter((r) => r.status >= 400);
        if (badResponses.length) {
          const sample = badResponses.slice(0, 4).map((r) => `${r.status} ${r.method} ${r.url}`).join("; ");
          failures.push(`show page observed ${badResponses.length} error response(s): ${sample}`);
        }
        if (show.fixture === "dataset") {
          facts.datasetName = ctx.fixtures.datasetName;
          if (ctx.fixtures.datasetName && !text.includes(ctx.fixtures.datasetName)) {
            failures.push(`show page does not display dataset name "${ctx.fixtures.datasetName}"`);
          }
        }
        if (show.fixture === "logicalDocument") {
          facts.documentName = ctx.fixtures.logicalDocumentName;
          if (ctx.fixtures.logicalDocumentName && !text.includes(ctx.fixtures.logicalDocumentName)) {
            failures.push(`show page does not display logical document name "${ctx.fixtures.logicalDocumentName}"`);
          }
        }
      }
      return { route, facts, failures };
    },
  };
}
