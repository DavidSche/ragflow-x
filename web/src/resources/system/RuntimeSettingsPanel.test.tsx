import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { RuntimeSettingsPanel } from "./RuntimeSettingsPanel";

const api = vi.hoisted(() => ({
  get: vi.fn(),
  patch: vi.fn(),
  post: vi.fn(),
  notify: vi.fn(),
}));

vi.mock("../../lib/api", () => ({
  ApiError: class ApiError extends Error {
    displayMessage: string;
    constructor(message: string) {
      super(message);
      this.displayMessage = message;
    }
  },
  api,
  unwrap: async <T,>(request: Promise<{ data: { data: T } }>) => (await request).data.data,
}));

vi.mock("ra-core", () => ({
  useNotify: () => api.notify,
  useTranslate: () => (key: string) => key,
  useLocaleState: () => ["zh", vi.fn()],
}));

vi.mock("../../lib/seal", () => ({
  sealRSAOAEPSHA256: async (_pem: string, plaintext: string) => `sealed:${plaintext}`,
}));

const settings = {
  revision: 4,
  desired_revision_id: "revision-4",
  deployment_effective_state: "applied_stale",
  deployment_state: {
    apply: "applied",
    heartbeat: "stale",
    ignored: 2,
    instances: 3,
    applied: 3,
    fresh: 1,
    newest_age_sec: 300,
    timeout_sec: 90,
    revision_id: "revision-4",
    basis:
      "1/1 instance(s) report revision revision-4 applied; 0/1 heartbeat(s) within 90s; " +
      "newest heartbeat 5m0s ago; 2 instance(s) silent beyond 20 heartbeat timeouts omitted",
  },
  groups: {
    security: {
      allowed_origins: {
        effective: ["https://old.example.com"],
        source: "yaml_env_db",
        editable: true,
        database_override: true,
        restart_required: false,
        risk_level: "high",
        impact: "expands cross-origin browser access",
        effective_mode: "hot_reload",
        type: "origin_list",
      },
    },
    alerting: {
      webhooks: {
        effective: [{ name: "ops", url: "https://alerts.example.com/hook", enabled: true }],
        source: "yaml_env_db",
        editable: true,
        database_override: true,
        restart_required: false,
        risk_level: "high",
        impact: "sends alerts to external systems",
        effective_mode: "hot_reload",
        type: "webhook_list",
      },
    },
    observability: {
      sample_ratio: {
        effective: 0.5,
        source: "yaml_env_db",
        editable: true,
        database_override: true,
        restart_required: false,
        risk_level: "low",
        impact: "changes trace sampling",
        effective_mode: "hot_reload",
        type: "number",
        min: 0,
        max: 1,
      },
      otel_trace_ui_url_template: {
        effective: "https://grafana.example.com/trace/{trace_id}?span={span_id}",
        source: "yaml_env",
        editable: false,
        database_override: false,
        restart_required: true,
        risk_level: "low",
        impact: "changes trace deep-link target persisted in evidence pointers",
        effective_mode: "deployment_controlled",
        type: "string",
      },
    },
  },
  runtime_instances: [
    {
      runtime_instance_id: "runtime-1",
      apply_status: "applied",
      apply_error: "",
      last_seen_at: "2026-09-08T00:00:00Z",
      heartbeat_state: "stale",
    },
  ],
  secret_references: {
    "observability.metrics_token": { id: "secret-id", version: 3 },
  },
};

describe("RuntimeSettingsPanel", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    api.get.mockImplementation((url: string) => {
      if (url.endsWith("/system/settings")) {
        return Promise.resolve({ status: 200, data: { code: 0, data: settings } });
      }
      if (url.includes("/revisions")) {
        return Promise.resolve({
          status: 200,
          data: { code: 0, data: { items: [{ id: "revision-3", revision: 3, revision_status: "created", created_by: "admin", created_at: "", note: "" }] } },
        });
      }
      if (url.endsWith("/public-key")) {
        return Promise.resolve({ status: 200, data: { code: 0, data: { public_key: "PUBLIC KEY" } } });
      }
      throw new Error(`unexpected GET ${url}`);
    });
  });

  it("submits list values by declared type and rotates secrets through the credential API", async () => {
    api.patch.mockResolvedValue({ status: 200, data: { code: 0, data: {} } });
    api.post.mockResolvedValue({ status: 200, data: { code: 0, data: {} } });
    render(<RuntimeSettingsPanel />);

    await screen.findByText("security.allowed_origins");
    expect(screen.getByText("扩大浏览器跨源访问范围")).toHaveClass("text-muted-foreground");
    expect(screen.getByText("将告警发送到外部系统")).not.toHaveClass("text-red-600");

    await screen.findByText("security.allowed_origins");
    // The instance row speaks the same two-word vocabulary as the deployment card above it:
    // apply status localized, liveness as a word, never a single "degraded".
    expect(screen.getByText(/runtime-1 · system\.deployment_apply_applied · system\.heartbeat_stale/)).toBeInTheDocument();

    // Deployment-controlled trace UI template (doc/104 §15): visible read-only
    // with a mono input and a deployment-control badge, never editable.
    const template = screen.getByLabelText("observability.otel_trace_ui_url_template") as HTMLInputElement;
    expect(template).toHaveValue("https://grafana.example.com/trace/{trace_id}?span={span_id}");
    expect(template).toHaveAttribute("readonly");
    expect(screen.getByText(/system\.settings_deployment_controlled/)).toBeInTheDocument();
    const origins = screen.getByText("security.allowed_origins").closest("label")?.querySelector("textarea") as HTMLTextAreaElement;
    fireEvent.change(origins, { target: { value: "https://new.example.com" } });
    fireEvent.click(screen.getByRole("checkbox", { name: "system.settings_confirm_high_risk" }));
    fireEvent.click(screen.getByRole("button", { name: "system.settings_save" }));
    await waitFor(() => expect(api.patch).toHaveBeenCalledWith("/system/settings", expect.objectContaining({
      expected_revision: 4,
      changes: { "security.allowed_origins": ["https://new.example.com"] },
    })));

    const ratio = screen.getByLabelText("observability.sample_ratio") as HTMLInputElement;
    expect(screen.getByRole("slider", { name: /observability\.sample_ratio/ })).toHaveValue("0.5");
    fireEvent.change(ratio, { target: { value: "2" } });
    expect(screen.getByText(/system\.settings_number_out_of_range/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "system.settings_save" })).toBeDisabled();
    fireEvent.change(screen.getByRole("slider", { name: /observability\.sample_ratio/ }), { target: { value: "0.8" } });
    expect(screen.queryByText(/system\.settings_number_out_of_range/)).not.toBeInTheDocument();

    const secret = screen.getByText("observability.metrics_token").closest("label")?.querySelector("input") as HTMLInputElement;
    fireEvent.change(secret, { target: { value: "next-secret" } });
    fireEvent.click(screen.getByRole("checkbox", { name: "system.settings_confirm_high_risk" }));
    fireEvent.click(screen.getAllByRole("button", { name: "system.settings_secret_save" })[0]);
    await waitFor(() => expect(api.post).toHaveBeenCalledWith(
      "/system/settings/secrets/observability.metrics_token",
      expect.objectContaining({ secret: "sealed:next-secret" }),
    ));
    expect(screen.getByText("runtime.report_token")).toBeInTheDocument();
  });

  it("requires an explicit rollback reason before rolling back", async () => {
    api.post.mockResolvedValue({ status: 200, data: { code: 0, data: {} } });
    render(<RuntimeSettingsPanel />);

    await screen.findByText(/#3 · created · admin/);
    fireEvent.click(screen.getByRole("checkbox", { name: "system.settings_confirm_high_risk" }));
    fireEvent.click(screen.getByRole("button", { name: "system.settings_rollback" }));
    expect(api.post).not.toHaveBeenCalled();
    expect(api.notify).toHaveBeenCalledWith("system.settings_rollback_note_invalid", expect.anything());

    fireEvent.change(screen.getByLabelText("system.settings_rollback_note"), {
      target: { value: "restore approved metrics token" },
    });
    fireEvent.click(screen.getByRole("button", { name: "system.settings_rollback" }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith("/system/settings/revisions/revision-3/rollback", {
      confirmed: true,
      note: "restore approved metrics token",
    }));
  });

  it("shows apply and heartbeat as two facts instead of one 'degraded' word", async () => {
    render(<RuntimeSettingsPanel />);
    await waitFor(() => expect(screen.getByTestId("settings-deployment")).toBeInTheDocument());

    // The rollup says what it is: applied, but not confirmed recently.
    expect(screen.getByTestId("settings-deployment").textContent).toContain("system.deployment_applied_stale");
    // And the two facts are separate readings, not a merged adjective.
    expect(screen.getByTestId("settings-deployment-apply").textContent).toContain("system.deployment_apply_applied");
    expect(screen.getByTestId("settings-deployment-heartbeat").textContent).toContain(
      "system.deployment_heartbeat_stale",
    );
    // The numbers are on screen: a verdict without a reading is what made this field untrusted.
    expect(screen.getByTestId("settings-deployment-basis").textContent).toContain("1/1 instance(s)");
    // Dead containers are kept as rows but must not vote; the count is on screen so nobody
    // has to guess why a green-looking host still says "2 instances" elsewhere.
    expect(screen.getByTestId("settings-deployment-ignored").textContent).toContain("2");
    // Machine-readable copy for the browser probe: same words the API sent, not the i18n text.
    const facts = screen.getByTestId("settings-deployment-state");
    expect(facts.getAttribute("data-apply")).toBe("applied");
    expect(facts.getAttribute("data-heartbeat")).toBe("stale");
    expect(facts.getAttribute("data-ignored")).toBe("2");
    // "1 of 3 nodes are confirming" has to be a number on screen, not something the reader
    // has to reconstruct from a basis sentence. This harness renders keys literally, so the
    // counts are asserted through the machine-readable copy and the distribution key itself;
    // the sentences themselves are covered by the zh/en parity tests.
    expect(facts.getAttribute("data-instances")).toBe("3");
    expect(facts.getAttribute("data-fresh")).toBe("1");
    expect(screen.getByTestId("settings-deployment-heartbeat").textContent).toContain("system.deployment_heartbeat_distribution");
    // The line under the two facts is composed from numbers, not pasted from the server.
    expect(facts.getAttribute("data-newest-age-sec")).toBe("300");
    expect(screen.getByTestId("settings-deployment-age").textContent).toContain("system.deployment_newest_heartbeat");
    expect(screen.getByTestId("settings-deployment-age").textContent).toContain("system.deployment_target_revision");
    // The English server sentence lives in the folded detail, not in the line people read.
    expect(screen.getByTestId("settings-deployment-age").textContent).not.toMatch(
      /instance\(s\) report revision|heartbeat\(s\) within/i,
    );
    // The server sentence is still available, one level down, as the audit trail.
    expect(screen.getByTestId("settings-deployment-basis").textContent).toContain("system.deployment_raw_basis");
    expect(screen.getByTestId("settings-deployment-basis").tagName).toBe("DETAILS");
    expect(screen.getByTestId("settings-deployment-apply").textContent).toContain("system.deployment_apply_distribution");
    expect(screen.queryByText("system.deployment_degraded")).not.toBeInTheDocument();
  });

  it("says 'never' instead of '0 seconds ago' when no heartbeat has ever arrived", async () => {
    api.get.mockImplementation((url: string) => {
      if (url.endsWith("/system/settings")) {
        return Promise.resolve({
          status: 200,
          data: {
            code: 0,
            data: {
              ...settings,
              deployment_effective_state: "not_initialized",
              deployment_state: {
                ...settings.deployment_state,
                apply: "none",
                heartbeat: "none",
                instances: 0,
                applied: 0,
                fresh: 0,
                ignored: 0,
                newest_age_sec: null,
                basis: "no setting revision has been written yet",
              },
            },
          },
        });
      }
      return Promise.resolve({ status: 200, data: { code: 0, data: { items: [] } } });
    });

    render(<RuntimeSettingsPanel />);

    const facts = await screen.findByTestId("settings-deployment-state");
    // A missing heartbeat is null on the wire and the word "never" on screen. If it ever
    // renders "0", a fresh boot looks like a healthy deployment.
    expect(facts.getAttribute("data-newest-age-sec")).toBe("never");
    expect(screen.getByTestId("settings-deployment-age").textContent).toContain(
      "system.deployment_newest_never",
    );
  });
});
