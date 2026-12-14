/**
 * FreshnessPolicyCard — the write surface of G4.
 *
 * The four cases below are the mistakes this card is shaped to prevent, not a tour of its
 * features:
 *
 *   a. an empty box must travel as `null`, never as `0` (0 minutes is a *different* promise:
 *      "must be observed continuously", and the server refuses it);
 *   b. the override form is filled from `own`, so saving an inherited field back does not pin
 *      it — the resolved view cannot tell "inherits 120" from "pins 120";
 *   c. a user without `freshness-policy:read` causes no request at all (a 403 toast on a page
 *      they are allowed to open teaches them to distrust the page);
 *   d. `configured: false` prints the backend's basis, because an empty form is not the same
 *      statement as "no promise is compared".
 */
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { FreshnessPolicyCard } from "./FreshnessPolicyCard";
import type { FreshnessPolicySettings } from "../datasets/freshness-types";

const mocks = vi.hoisted(() => ({
  apiGet: vi.fn(),
  apiPut: vi.fn(),
  apiDelete: vi.fn(),
  notify: vi.fn(),
  canRead: vi.fn(),
  canManageTenant: vi.fn(),
  canManageDataset: vi.fn(),
}));

const translate = (key: string) => key;

vi.mock("ra-core", () => ({
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
  useCanAccess: ({ resource, action }: { resource: string; action: string }) => {
    if (resource === "freshness-policy" && action === "read") return mocks.canRead();
    if (resource === "freshness-policy" && action === "manage") return mocks.canManageTenant();
    return mocks.canManageDataset();
  },
}));

vi.mock("@/lib/api", () => ({
  api: { get: mocks.apiGet, put: mocks.apiPut, delete: mocks.apiDelete },
  ApiError: class ApiError extends Error {
    displayMessage = "boom";
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const ALLOWED = { canAccess: true, isPending: false };
const DENIED = { canAccess: false, isPending: false };

const policy = (overrides: Record<string, unknown> = {}) => ({
  configured: false,
  source: "unconfigured",
  sync_sla_minutes: null,
  publish_sla_minutes: null,
  check_interval_minutes: null,
  content_review_days: null,
  basis: "no freshness policy saved for this workspace",
  ...overrides,
});

const settings = (overrides: Partial<FreshnessPolicySettings> = {}): FreshnessPolicySettings => ({
  tenant: policy(),
  overrides: [],
  ...overrides,
});

describe("FreshnessPolicyCard", () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mocks.canRead.mockReturnValue(ALLOWED);
    mocks.canManageTenant.mockReturnValue(ALLOWED);
    mocks.canManageDataset.mockReturnValue(ALLOWED);
    mocks.apiGet.mockResolvedValue({ data: { data: settings() } });
    mocks.apiPut.mockResolvedValue({ data: { data: settings() } });
    mocks.apiDelete.mockResolvedValue({ data: { data: settings() } });
  });

  it("sends an empty box as null and a filled one as that number", async () => {
    const user = userEvent.setup();
    render(<FreshnessPolicyCard />);

    await waitFor(() => expect(screen.getByTestId("freshness-policy-save")).toBeInTheDocument());
    // The fixture has nothing configured, so the form starts empty: the basis is printed, and
    // the boxes are blank — not pre-filled with 0.
    expect(screen.getByTestId("freshness-policy-summary-basis").textContent).toContain(
      "no freshness policy saved for this workspace",
    );
    expect((screen.getByTestId("freshness-policy-input-sync_sla_minutes") as HTMLInputElement).value).toBe(
      "",
    );

    await user.type(screen.getByTestId("freshness-policy-input-sync_sla_minutes"), "120");
    await user.click(screen.getByTestId("freshness-policy-save"));

    await waitFor(() => expect(mocks.apiPut).toHaveBeenCalledTimes(1));
    expect(mocks.apiPut).toHaveBeenCalledWith("/knowledge-freshness/policy", {
      sync_sla_minutes: 120,
      publish_sla_minutes: null,
      check_interval_minutes: null,
      content_review_days: null,
    });
    // And the card re-reads once: the tenant PUT returns the settings, but the override PUTs do
    // not, so one read path keeps both halves of the card telling the same story.
    await waitFor(() => expect(mocks.apiGet).toHaveBeenCalledTimes(2));
  });

  it("refuses a fractional threshold instead of rounding it into a promise", async () => {
    const user = userEvent.setup();
    render(<FreshnessPolicyCard />);
    await waitFor(() => expect(screen.getByTestId("freshness-policy-save")).toBeInTheDocument());

    await user.type(screen.getByTestId("freshness-policy-input-sync_sla_minutes"), "12.5");
    await user.click(screen.getByTestId("freshness-policy-save"));

    expect(mocks.apiPut).not.toHaveBeenCalled();
    expect(mocks.notify).toHaveBeenCalledWith("datasets.freshness_policy_number_invalid", {
      type: "error",
    });
  });

  it("fills an override form from `own`, so an inherited field is not silently pinned", async () => {
    const user = userEvent.setup();
    mocks.apiGet.mockResolvedValue({
      data: {
        data: settings({
          tenant: policy({ configured: true, source: "tenant", sync_sla_minutes: 120 }),
          overrides: [
            {
              dataset_id: "d1",
              name: "pilot",
              policy: policy({
                configured: true,
                source: "dataset",
                sync_sla_minutes: 120,
                publish_sla_minutes: 240,
              }),
              // The row pins publish only; sync 120 is the default showing through the
              // resolved view. Editing must open with publish=240 and sync empty.
              own: {
                sync_sla_minutes: null,
                publish_sla_minutes: 240,
                check_interval_minutes: null,
                content_review_days: null,
              },
            },
          ],
        }),
      },
    });
    render(<FreshnessPolicyCard />);

    await waitFor(() =>
      expect(screen.getByTestId("freshness-policy-override-name").textContent).toBe("pilot"),
    );
    expect(screen.getByTestId("freshness-policy-override-own").textContent).toBe(
      "datasets.freshness_policy_pins",
    );

    await user.click(screen.getByTestId("freshness-policy-override-edit"));
    expect(
      (screen.getByTestId("freshness-policy-override-input-sync_sla_minutes") as HTMLInputElement).value,
    ).toBe("");
    expect(
      (screen.getByTestId("freshness-policy-override-input-publish_sla_minutes") as HTMLInputElement).value,
    ).toBe("240");

    await user.click(screen.getByTestId("freshness-policy-override-save"));
    await waitFor(() => expect(mocks.apiPut).toHaveBeenCalledTimes(1));
    // sync stays null: the saved body is the row's own thresholds, not the resolved policy.
    expect(mocks.apiPut).toHaveBeenCalledWith("/datasets/d1/freshness/policy", {
      sync_sla_minutes: null,
      publish_sla_minutes: 240,
      check_interval_minutes: null,
      content_review_days: null,
    });
  });

  it("clears an override by deleting the row rather than writing four nulls", async () => {
    const user = userEvent.setup();
    mocks.apiGet.mockResolvedValue({
      data: {
        data: settings({
          overrides: [
            {
              dataset_id: "d1",
              name: "pilot",
              policy: policy({ configured: false }),
              own: {
                sync_sla_minutes: 90,
                publish_sla_minutes: null,
                check_interval_minutes: null,
                content_review_days: null,
              },
            },
          ],
        }),
      },
    });
    render(<FreshnessPolicyCard />);

    await waitFor(() => expect(screen.getByTestId("freshness-policy-override-edit")).toBeInTheDocument());
    await user.click(screen.getByTestId("freshness-policy-override-edit"));
    await user.click(screen.getByTestId("freshness-policy-override-clear"));

    await waitFor(() => expect(mocks.apiDelete).toHaveBeenCalledWith("/datasets/d1/freshness/policy"));
    expect(mocks.apiPut).not.toHaveBeenCalled();
  });

  it("makes no request at all for a reader without the policy permission", async () => {
    mocks.canRead.mockReturnValue({ canAccess: false, isPending: false });
    render(<FreshnessPolicyCard />);

    await waitFor(() => expect(screen.getByTestId("freshness-policy-noaccess")).toBeInTheDocument());
    expect(mocks.apiGet).not.toHaveBeenCalled();
    expect(screen.queryByTestId("freshness-policy-error")).not.toBeInTheDocument();
  });

  it("shows the readings with no control when the role can read but not manage", async () => {
    mocks.canManageTenant.mockReturnValue(DENIED);
    mocks.canManageDataset.mockReturnValue(DENIED);
    render(<FreshnessPolicyCard />);

    await waitFor(() => expect(screen.getByTestId("freshness-policy-readonly")).toBeInTheDocument());
    expect(screen.queryByTestId("freshness-policy-save")).not.toBeInTheDocument();
    expect(screen.queryByTestId("freshness-policy-input-sync_sla_minutes")).not.toBeInTheDocument();
    expect(screen.getByTestId("freshness-policy-summary")).toBeInTheDocument();
  });

  it("prints an empty override list as a sentence, not as a blank area", async () => {
    render(<FreshnessPolicyCard />);
    await waitFor(() =>
      expect(screen.getByTestId("freshness-policy-overrides-empty")).toBeInTheDocument(),
    );
    expect(screen.getByTestId("freshness-policy-overrides-empty").textContent).toBe(
      "datasets.freshness_policy_overrides_empty",
    );
  });
});
