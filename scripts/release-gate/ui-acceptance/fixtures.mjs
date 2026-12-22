// Preflight and per-run fixtures.
//
// The suite holds no host and no credential: RGX_BASE/RGX_USER/RGX_PASSWORD are
// required. Fixtures created for L3 are named ui-accept-<stamp> and removed in
// a finally block, so a failed run never leaves a temporary user behind on
// purpose (if cleanup fails, the leftover is named in the evidence).
import { SetupError, readBuiltBundle, servedBundleFromHtml } from "./harness.mjs";

function trimBase(base) {
  return String(base ?? "").replace(/\/+$/, "");
}

export async function apiRequest({ base, method = "GET", path, token, body }) {
  const headers = {};
  if (token) headers.authorization = `Bearer ${token}`;
  if (body !== undefined) headers["content-type"] = "application/json";
  let response;
  try {
    response = await fetch(`${trimBase(base)}/api/v1${path}`, {
      method,
      headers,
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch (error) {
    throw new SetupError(`cannot reach ${trimBase(base)}${path}: ${error?.message ?? error}`);
  }
  const text = await response.text();
  let parsed = null;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    parsed = { raw: text.slice(0, 500) };
  }
  return { status: response.status, body: parsed, data: parsed?.data };
}

export async function preflight({ base, user, password, repoRoot }) {
  if (!base || !user || !password) throw new SetupError("missing RGX_BASE, RGX_USER or RGX_PASSWORD — this suite holds no host and no credential, so a run without them is a setup problem (exit 2), not a verdict");
  const normalizedBase = trimBase(base);
  const ready = await apiRequest({ base: normalizedBase, path: "/readyz" });
  if (ready.status !== 200) {
    throw new SetupError(`readyz answered ${ready.status} at ${normalizedBase}/api/v1/readyz — not a deployment this suite can accept`);
  }
  const login = await apiRequest({
    base: normalizedBase,
    method: "POST",
    path: "/auth/login",
    body: { username: user, password },
  });
  if (login.status !== 200 || !login.data?.token) {
    throw new SetupError(`admin login failed (${login.status} ${login.body?.message ?? "no message"}) — credentials or host are wrong`);
  }
  const me = await apiRequest({ base: normalizedBase, path: "/auth/me", token: login.data.token });
  if (me.status !== 200 || !me.data?.id) {
    throw new SetupError(`/auth/me failed after login (${me.status})`);
  }
  let servedBundle = null;
  try {
    const html = await (await fetch(`${normalizedBase}/`)).text();
    servedBundle = servedBundleFromHtml(html);
  } catch {
    servedBundle = null;
  }
  const builtBundle = repoRoot ? readBuiltBundle(repoRoot) : null;
  return {
    base: normalizedBase,
    token: login.data.token,
    identity: me.data,
    servedBundle,
    builtBundle,
    approvalEnabled: Boolean(me.data.approval_enabled),
  };
}

export async function createFixtures({ base, token, identity, log = () => {} }) {
  const stamp = `${new Date().toISOString().replace(/[-:.TZ]/g, "").slice(0, 14)}-${Math.random().toString(36).slice(2, 6)}`;
  const viewerPassword = `UiAccept-${stamp}!aA1`;
  const fixtures = {
    stamp,
    tenantId: null,
    tenantName: `ui-accept-${stamp}`,
    viewerUserId: null,
    viewerUsername: `ui-accept-viewer-${stamp}`,
    viewerPassword,
    datasetId: null,
    datasetName: null,
    datasetTenantId: null,
    ownDatasetId: null,
    ownDatasetName: null,
    logicalDocumentId: null,
    logicalDocumentName: null,
    cleanup: "not-run",
    leftovers: [],
  };

  const tenant = await apiRequest({
    base,
    method: "POST",
    path: "/tenants",
    token,
    body: { name: fixtures.tenantName },
  });
  if (tenant.status !== 200 && tenant.status !== 201) {
    throw new SetupError(`could not create fixture tenant (${tenant.status} ${tenant.body?.message ?? ""})`);
  }
  fixtures.tenantId = tenant.data?.id ?? tenant.data?.ID ?? null;
  if (!fixtures.tenantId) throw new SetupError("fixture tenant create answered no id");

  const viewer = await apiRequest({
    base,
    method: "POST",
    path: "/users",
    token,
    body: {
      username: fixtures.viewerUsername,
      password: viewerPassword,
      email: `${fixtures.viewerUsername}@example.invalid`,
      role: "viewer",
      tenant_id: fixtures.tenantId,
    },
  });
  if (viewer.status !== 200 && viewer.status !== 201) {
    // Clean the half-made tenant before reporting setup failure.
    await apiRequest({ base, method: "DELETE", path: `/tenants/${fixtures.tenantId}?force=true`, token }).catch(() => {});
    throw new SetupError(`could not create fixture viewer (${viewer.status} ${viewer.body?.message ?? ""})`);
  }
  fixtures.viewerUserId = viewer.data?.id ?? viewer.data?.ID ?? null;
  if (!fixtures.viewerUserId) throw new SetupError("fixture viewer create answered no id");
  log(`fixtures: tenant=${fixtures.tenantName} viewer=${fixtures.viewerUsername}`);

  const datasets = await apiRequest({ base, path: "/datasets?scope=all", token });
  if (datasets.status === 200 && Array.isArray(datasets.data)) {
    const own = datasets.data.find((item) => item.tenant_id === identity.tenant_id);
    const foreign = datasets.data.find((item) => item.tenant_id && item.tenant_id !== identity.tenant_id);
    const chosen = foreign ?? own ?? datasets.data[0] ?? null;
    if (chosen) {
      fixtures.datasetId = chosen.id;
      fixtures.datasetName = chosen.name;
      fixtures.datasetTenantId = chosen.tenant_id;
    }
    if (own) {
      fixtures.ownDatasetId = own.id;
      fixtures.ownDatasetName = own.name;
    }
  }

  const logical = await apiRequest({ base, path: "/logical-documents", token });
  const logicalItems = logical.data?.items ?? (Array.isArray(logical.data) ? logical.data : []);
  if (logical.status === 200 && logicalItems.length) {
    fixtures.logicalDocumentId = logicalItems[0].id;
    fixtures.logicalDocumentName = logicalItems[0].name;
  }
  return fixtures;
}

export async function cleanupFixtures({ base, token, fixtures }) {
  if (!fixtures) return "not-run";
  const errors = [];
  if (fixtures.viewerUserId) {
    const res = await apiRequest({ base, method: "DELETE", path: `/users/${fixtures.viewerUserId}`, token }).catch((error) => ({
      status: 0,
      body: { message: String(error?.message ?? error) },
    }));
    if (res.status >= 400) errors.push(`user delete ${res.status}: ${res.body?.message ?? ""}`);
  }
  if (fixtures.tenantId) {
    const res = await apiRequest({ base, method: "DELETE", path: `/tenants/${fixtures.tenantId}?force=true`, token }).catch((error) => ({
      status: 0,
      body: { message: String(error?.message ?? error) },
    }));
    if (res.status >= 400) errors.push(`tenant delete ${res.status}: ${res.body?.message ?? ""}`);
  }
  if (errors.length) {
    fixtures.leftovers = errors;
    fixtures.cleanup = `failed: ${errors.join("; ")}`;
  } else {
    fixtures.cleanup = "ok";
  }
  await apiRequest({ base, method: "POST", path: "/auth/logout", token }).catch(() => {});
  return fixtures.cleanup;
}
