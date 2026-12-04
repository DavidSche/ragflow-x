import { describe, expect, it } from "vitest";
import {
  BEGIN_WEBHOOK_MODE,
  OPERATOR_FORMS,
  defaultParams,
  normalizeBeginMode,
  operatorFormFor,
  seedWebhookDefaults,
} from "./operatorForms";

/**
 * The Begin panel's field list is a contract with the engine, not a layout
 * choice. Two of its eleven fields decide whether an external caller can reach
 * the agent at all:
 *
 *   - `mode` must be the word `Webhook` (`agent_webhook.go::findWebhookBegin`),
 *   - `security` must exist, because an empty block fails closed
 *     (`agent_webhook_security.go`).
 *
 * Both used to be absent or misspelled and nothing failed until a real request
 * arrived. A name-set snapshot is crude on purpose: it is the only assertion
 * that notices a field being *removed*, which is exactly how these two went
 * missing.
 */
export const BEGIN_FIELD_NAMES = [
  "mode",
  "enablePrologue",
  "prologue",
  "layout_recognize",
  "inputs",
  "methods",
  "content_types",
  "schema",
  "security",
  "execution_mode",
  "response",
];

describe("Begin operator form", () => {
  it("carries every parameter the engine reads, and nothing it ignores", () => {
    const names = (OPERATOR_FORMS.Begin.fields ?? []).map((f) => f.name);
    expect(names).toEqual(BEGIN_FIELD_NAMES);
  });

  it("offers the capitalised mode the engine compares against", () => {
    const mode = operatorFormFor("Begin")?.fields.find((f) => f.name === "mode");
    const values = (mode?.options ?? []).map((o) => o.value);
    expect(values).toContain(BEGIN_WEBHOOK_MODE);
    // The lowercase spelling compiled, saved and then reported "not configured"
    // at the first external request — never again.
    expect(values).not.toContain("webhook");
    expect(mode?.default).toBe("conversational");
  });

  it("hides the webhook block behind the mode instead of deleting it", () => {
    const hidden = (OPERATOR_FORMS.Begin.fields ?? []).filter((f) => f.webhookOnly);
    expect(hidden.map((f) => f.name)).toEqual([
      "methods",
      "content_types",
      "schema",
      "security",
      "execution_mode",
      "response",
    ]);
    for (const f of hidden) {
      expect(f.visibleWhen).toEqual({ field: "mode", equals: [BEGIN_WEBHOOK_MODE] });
    }
  });

  it("does not offer a content type the engine answers 501 for", () => {
    const field = operatorFormFor("Begin")?.fields.find((f) => f.name === "content_types");
    const values = (field?.options ?? []).map((o) => o.value);
    expect(values).toContain("application/json");
    expect(values).not.toContain("multipart/form-data");
  });
});

describe("normalizeBeginMode", () => {
  it("reads the spelling older canvases stored", () => {
    expect(normalizeBeginMode("webhook")).toBe(BEGIN_WEBHOOK_MODE);
    expect(normalizeBeginMode("WEBHOOK")).toBe(BEGIN_WEBHOOK_MODE);
  });

  it("leaves every other mode alone", () => {
    expect(normalizeBeginMode("conversational")).toBe("conversational");
    expect(normalizeBeginMode("task")).toBe("task");
    expect(normalizeBeginMode(undefined)).toBe("");
    expect(normalizeBeginMode(null)).toBe("");
  });
});

describe("seedWebhookDefaults", () => {
  it("gives a conversational Begin no webhook parameters at all", () => {
    const form = seedWebhookDefaults(defaultParams("Begin"));
    for (const name of ["methods", "content_types", "schema", "security", "execution_mode", "response"]) {
      expect(form[name]).toBeUndefined();
    }
  });

  it("makes a fresh webhook reachable, with anonymity stated rather than implied", () => {
    const form = seedWebhookDefaults({ mode: "webhook", inputs: [] });
    expect(form.mode).toBe(BEGIN_WEBHOOK_MODE);
    expect(form.methods).toEqual(["POST"]);
    expect(form.content_types).toBe("application/json");
    expect(form.schema).toEqual({ query: [], headers: [], body: [] });
    expect(form.security.auth_type).toBe("none");
    // The engine refuses a security block with neither allow_anonymous nor a
    // credential, so the panel default has to say it out loud.
    expect(form.security.allow_anonymous).toBe(true);
    expect(form.security.max_body_size).toBe("10MB");
    expect(form.execution_mode).toBe("Streaming");
    expect(form.response).toEqual({ status: 200, body_template: "" });
  });

  it("never overwrites a configured node", () => {
    const configured = {
      mode: BEGIN_WEBHOOK_MODE,
      methods: ["POST", "PUT"],
      security: { auth_type: "token", auth_token: "t0k", max_body_size: "1MB", ip_whitelist: ["203.0.113.10"] },
      execution_mode: "Immediately",
    };
    const form = seedWebhookDefaults(configured);
    expect(form.methods).toEqual(["POST", "PUT"]);
    expect(form.security).toEqual(configured.security);
    expect(form.security.allow_anonymous).toBeUndefined();
    expect(form.execution_mode).toBe("Immediately");
    // Missing siblings are still filled: the point is a complete form, not a
    // rewrite of the answers already there.
    expect(form.schema).toEqual({ query: [], headers: [], body: [] });
    expect(form.response).toEqual({ status: 200, body_template: "" });
  });

  it("hands each node its own objects instead of sharing the declared defaults", () => {
    const a = seedWebhookDefaults({ mode: BEGIN_WEBHOOK_MODE });
    const b = seedWebhookDefaults({ mode: BEGIN_WEBHOOK_MODE });
    (a.security.ip_whitelist as string[]).push("203.0.113.12");
    expect(b.security.ip_whitelist).toEqual([]);
  });
});
