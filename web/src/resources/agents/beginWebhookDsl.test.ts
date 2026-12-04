import { describe, expect, it } from "vitest";
import { graphToDsl, transformBeginParams } from "./dslUtils";

/**
 * The panel edits request parameters as rows; the engine reads JSON-Schema.
 * Nothing in between used to convert them, so `schema.body` stayed an array and
 * `applyWebhookSchema` found no `properties` — it then produced an *empty* body
 * map without an error, and every `{begin@body.x}` reference failed with
 * `Can't find variable`. That is the same sentence a canvas with no payload
 * produces, which is why the two defects looked like one.
 */
const beginNode = (form: Record<string, any>) => ({
  id: "begin",
  type: "beginNode",
  position: { x: 0, y: 0 },
  data: { label: "Begin", name: "begin", form },
});

describe("transformBeginParams", () => {
  it("turns request rows into the JSON-Schema the engine reads", () => {
    const params = transformBeginParams({
      mode: "Webhook",
      schema: {
        query: [{ key: "q", type: "string", required: true }],
        headers: [{ key: "x-request-id", type: "string", required: false }],
        body: [
          { key: "order_id", type: "string", required: true },
          { key: "amount", type: "number", required: false },
        ],
      },
    });
    expect(params.schema.body).toEqual({
      type: "object",
      required: ["order_id"],
      properties: { order_id: { type: "string" }, amount: { type: "number" } },
    });
    expect(params.schema.query.properties).toEqual({ q: { type: "string" } });
    expect(params.schema.query.required).toEqual(["q"]);
    expect(params.schema.headers.required).toEqual([]);
  });

  it("registers body.x / headers.x / query.x as outputs, the way RAGFlow does", () => {
    const params = transformBeginParams({
      mode: "Webhook",
      schema: {
        query: [{ key: "q", type: "string" }],
        headers: [{ key: "x-request-id", type: "string" }],
        body: [{ key: "order_id", type: "string" }],
      },
    });
    expect(params.outputs).toEqual({
      "query.q": { type: "string" },
      "headers.x-request-id": { type: "string" },
      "body.order_id": { type: "string" },
    });
  });

  it("normalises the lowercase mode older canvases stored", () => {
    expect(transformBeginParams({ mode: "webhook" }).mode).toBe("Webhook");
    expect(transformBeginParams({ mode: "task" }).mode).toBe("task");
  });

  it("keeps allow_anonymous only under auth_type none, because it is a bypass", () => {
    const anonymous = transformBeginParams({
      mode: "Webhook",
      security: { auth_type: "none", allow_anonymous: true, max_body_size: "10MB" },
    });
    expect(anonymous.security.allow_anonymous).toBe(true);

    for (const auth_type of ["token", "basic", "jwt"]) {
      const secured = transformBeginParams({
        mode: "Webhook",
        security: { auth_type, allow_anonymous: true, auth_token: "t", max_body_size: "10MB" },
      });
      expect(secured.security.allow_anonymous).toBeUndefined();
    }

    // `none` without the explicit flag stays closed: the engine fail-closes on
    // silence, and so must the panel's output.
    const silent = transformBeginParams({ mode: "Webhook", security: { auth_type: "none" } });
    expect(silent.security.allow_anonymous).toBeUndefined();
  });

  it("flattens the row-shaped lists into the string arrays the engine expects", () => {
    const params = transformBeginParams({
      mode: "Webhook",
      security: {
        auth_type: "jwt",
        ip_whitelist: [{ value: "203.0.113.10" }, { value: "203.0.113.0/24" }],
        jwt: { algorithm: "hs256", required_claims: [{ value: "sub" }, { value: "iss" }] },
      },
    });
    expect(params.security.ip_whitelist).toEqual(["203.0.113.10", "203.0.113.0/24"]);
    expect(params.security.jwt.required_claims).toEqual(["sub", "iss"]);
  });

  it("accepts a comma-separated whitelist from a hand-written canvas", () => {
    const params = transformBeginParams({
      mode: "Webhook",
      security: { auth_type: "none", allow_anonymous: true, ip_whitelist: "203.0.113.10, 203.0.113.11" },
    });
    expect(params.security.ip_whitelist).toEqual(["203.0.113.10", "203.0.113.11"]);
  });

  it("converts declared inputs from the row list to the object map", () => {
    const params = transformBeginParams({
      mode: "conversational",
      inputs: [{ key: "city", type: "line", name: "城市", value: "", optional: true }],
    });
    expect(params.inputs).toEqual({ city: { type: "line", name: "城市", value: "", optional: true } });
  });

  it("leaves an already-engine-shaped canvas byte-identical", () => {
    // Re-saving an imported RAGFlow canvas must not damage it: the schema is
    // JSON-Schema already, the lists are strings, the inputs are a map.
    const engineShaped = {
      mode: "Webhook",
      inputs: { city: { type: "line" } },
      schema: {
        body: { type: "object", required: ["order_id"], properties: { order_id: { type: "string" } } },
      },
      security: { auth_type: "token", auth_token: "t", ip_whitelist: ["203.0.113.10"] },
      outputs: { "body.order_id": { type: "string" } },
    };
    expect(transformBeginParams(engineShaped)).toEqual(engineShaped);
  });

  it("does not invent a security block, so a legacy canvas stays fail-closed", () => {
    const params = transformBeginParams({ mode: "webhook", inputs: [] });
    expect(params.mode).toBe("Webhook");
    expect(params.security).toBeUndefined();
  });
});

describe("graphToDsl on a webhook Begin", () => {
  it("writes the converted parameters into components, not just into the graph", () => {
    const dsl = graphToDsl(
      [
        beginNode({
          mode: "webhook",
          schema: { query: [], headers: [], body: [{ key: "order_id", type: "string", required: true }] },
          security: { auth_type: "none", allow_anonymous: true, max_body_size: "10MB" },
        }),
      ] as any,
      [],
      { components: {}, graph: { nodes: [], edges: [] } },
    );
    const params = dsl.components.begin.obj.params;
    expect(params.mode).toBe("Webhook");
    expect(params.schema.body.properties.order_id.type).toBe("string");
    expect(params.schema.body.required).toEqual(["order_id"]);
    expect(params.security.allow_anonymous).toBe(true);
    expect(params.outputs["body.order_id"]).toEqual({ type: "string" });
  });

  it("keeps an untouched Begin on the previous component when the form is empty", () => {
    // `form` empty means "this node was never opened in the inspector"; the
    // previous params must survive instead of being replaced by {}.
    const dsl = graphToDsl(
      [{ ...beginNode({}), data: { label: "Begin", name: "begin" } }] as any,
      [],
      { components: { begin: { obj: { component_name: "Begin", params: { mode: "Webhook" } } } } },
    );
    expect(dsl.components.begin.obj.params.mode).toBe("Webhook");
  });
});
