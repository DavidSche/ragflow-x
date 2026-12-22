/**
 * Guards for the release form and its receipt (D5, doc/366 §11.4).
 *
 * Each test exists because the form could be written the other way and still look right:
 *
 *  * "no defaulted declaration" vs "applied is the common case, pre-select it" — both render two
 *    radio buttons; only a test that opens the form and checks the *submit* state tells them
 *    apart.
 *  * "the reason rule is the server's" vs "send it and let the server complain" — the difference
 *    is a request that was never made, so it can only be asserted on the client.
 *  * `41196` vs `41197` — both are `409` with a Chinese sentence. Only the counterfactual pair
 *    (one re-reads the list, the other keeps the typed text) shows that the form read the code
 *    instead of the status.
 *  * "the receipt is the server's" vs "the receipt is my identity" — needs a payload whose
 *    `released_by` is *not* the console's user; with a payload where they match, both
 *    implementations print the same text.
 */
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "@/lib/api";
import { PublishAttemptReleaseForm, PublishAttemptReleaseReceipt } from "./PublishAttemptReleaseForm";
import type { PublishAttemptItem, PublishAttemptResolutionEcho } from "./publish-attempt-types";

const mocks = vi.hoisted(() => ({
  apiPost: vi.fn(),
  notify: vi.fn(),
}));

/** Every translation the components asked for, so a value passed through `%{…}` can be checked. */
const translateCalls: Array<{ key: string; options?: Record<string, unknown> }> = [];

const translate = (key: string, options?: Record<string, unknown>) => {
  translateCalls.push({ key, options });
  if (!options) return key;
  return Object.entries(options).reduce(
    (text, [name, value]) => (name === "_" ? text : text.replace(`%{${name}}`, String(value))),
    key,
  );
};

vi.mock("ra-core", () => ({
  useGetIdentity: () => ({ data: { tenant_id: "tenant-1" }, isLoading: false }),
  useNotify: () => mocks.notify,
  useTranslate: () => translate,
}));

vi.mock("@/lib/api", () => ({
  api: { post: mocks.apiPost },
  ApiError: class ApiError extends Error {
    readonly status: number;
    readonly code: number;
    readonly displayMessage: string;
    constructor(status: number, code: number, message: string, displayMessage?: string) {
      super(message);
      this.status = status;
      this.code = code;
      this.displayMessage = displayMessage ?? message;
    }
  },
  unwrap: (promise: Promise<{ data: { data: unknown } }>) =>
    promise.then((response) => response.data.data),
}));

const attempt = (overrides: Partial<PublishAttemptItem> = {}): PublishAttemptItem => ({
  id: "att-1",
  logical_document_id: "doc-1",
  new_version_id: "ver-2",
  state: "manual_review",
  provable_phase: "unknown",
  engine_phase: "new_enabled",
  attempts: 2,
  document_name: "policy.md",
  version: 3,
  previous_version: 2,
  can_resolve: true,
  updated_at: "2026-12-01T10:00:00Z",
  ...overrides,
});

const echo = (overrides: Partial<PublishAttemptResolutionEcho> = {}): PublishAttemptResolutionEcho => ({
  resolution: "applied",
  observed_engine_phase: "applied",
  released_by: "audit-actor",
  resolved_at: "2026-12-04T10:00:00Z",
  attempt: { ...attempt(), state: "committed", engine_phase: "old_disabled" },
  ...overrides,
});

const renderForm = (item: PublishAttemptItem = attempt()) => {
  const onReleased = vi.fn();
  const onStaleList = vi.fn();
  const onCancel = vi.fn();
  render(<PublishAttemptReleaseForm item={item} onReleased={onReleased} onStaleList={onStaleList} onCancel={onCancel} />);
  return { onReleased, onStaleList, onCancel };
};

const submitButton = () => screen.getByTestId("publish-attempt-release-submit") as HTMLButtonElement;

beforeEach(() => {
  mocks.apiPost.mockReset();
  mocks.notify.mockReset();
  translateCalls.length = 0;
});

describe("PublishAttemptReleaseForm", () => {
  it("will not send an unanswered declaration", async () => {
    renderForm();
    // Nothing pre-selected: "I am not sure" must not be spellable as one of the two words.
    expect((screen.getByTestId("publish-attempt-release-choice-applied") as HTMLInputElement).checked).toBe(false);
    expect((screen.getByTestId("publish-attempt-release-choice-not_applied") as HTMLInputElement).checked).toBe(false);
    expect(submitButton().disabled).toBe(true);

    // A reason alone is not a declaration.
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "looked at RAGFlow");
    expect(submitButton().disabled).toBe(true);

    // A declaration alone is not a reason.
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.clear(screen.getByTestId("publish-attempt-release-reason"));
    expect(submitButton().disabled).toBe(true);

    // Whitespace is not a reason either: the server trims before it decides.
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "    ");
    expect(submitButton().disabled).toBe(true);

    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "checked");
    expect(submitButton().disabled).toBe(false);
  });

  it("refuses a reason the server would refuse, without spending a request", async () => {
    renderForm();
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-not_applied"));
    const reason = screen.getByTestId("publish-attempt-release-reason") as HTMLTextAreaElement;

    // One character over the boundary: the sentence appears and the button closes.
    await userEvent.click(reason);
    await userEvent.paste("x".repeat(513));
    expect(screen.getByTestId("publish-attempt-release-reason-problem").textContent).toBe(
      "datasets.publish_attempt_release_reason_too_long",
    );
    expect(submitButton().disabled).toBe(true);

    // Exactly at the boundary the form is willing, and it never truncates what it sends.
    await userEvent.clear(reason);
    await userEvent.click(reason);
    await userEvent.paste("y".repeat(512));
    expect(screen.queryByTestId("publish-attempt-release-reason-problem")).toBeNull();
    expect(submitButton().disabled).toBe(false);
    expect(reason.value.length).toBe(512);
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });

  it("posts the two words it was given and hands the answer over untouched", async () => {
    mocks.apiPost.mockResolvedValue({ data: { data: echo() } });
    const { onReleased } = renderForm();

    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "  metadata is the new snapshot  ");
    await userEvent.click(submitButton());

    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    const [url, body] = mocks.apiPost.mock.calls[0] as [string, Record<string, unknown>];
    expect(url).toBe("/logical-documents/doc-1/publish-attempts/att-1/resolution");
    // The trimmed reason travels; nothing is reworded, and no third field is invented.
    expect(body).toEqual({ resolution: "applied", reason: "metadata is the new snapshot" });
    // The panel prints the payload, so it must arrive exactly as the server wrote it.
    expect(onReleased).toHaveBeenCalledWith(echo());
  });

  it("applies the cross-workspace write scope to the release route", async () => {
    mocks.apiPost.mockResolvedValue({ data: { data: echo() } });
    render(
      <PublishAttemptReleaseForm
        item={attempt()}
        onReleased={vi.fn()}
        onStaleList={vi.fn()}
        onCancel={vi.fn()}
        scopePath={(path) => `${path}?scope=specific&tenant_id=tenant-2`}
      />,
    );
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "external workspace");
    await userEvent.click(submitButton());
    await waitFor(() => expect(mocks.apiPost).toHaveBeenCalledTimes(1));
    expect(mocks.apiPost.mock.calls[0]?.[0]).toBe(
      "/logical-documents/doc-1/publish-attempts/att-1/resolution?scope=specific&tenant_id=tenant-2",
    );
  });

  it("keeps the typed reason when the engine disagrees (41197)", async () => {
    mocks.apiPost.mockRejectedValue(new ApiError(409, 41197, "conflict", "引擎实际状态不支持你声明的结论"));
    const { onStaleList, onReleased } = renderForm();

    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "saw the new snapshot");
    await userEvent.click(submitButton());

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-refusal")).toBeTruthy());
    expect(screen.getByTestId("publish-attempt-release-refusal").dataset.branch).toBe("engine_mismatch");
    expect(screen.getByTestId("publish-attempt-release-refusal-branch").textContent).toBe(
      "datasets.publish_attempt_release_refused_engine_mismatch",
    );
    // The server's own sentence is printed too: it is the one that names the remedy.
    expect(screen.getByTestId("publish-attempt-release-refusal-sentence").textContent).toBe(
      "引擎实际状态不支持你声明的结论",
    );
    // Nothing was written, so the list is still true and the sentence is still worth keeping.
    expect(onStaleList).not.toHaveBeenCalled();
    expect((screen.getByTestId("publish-attempt-release-reason") as HTMLTextAreaElement).value).toBe(
      "saw the new snapshot",
    );
    expect(submitButton().disabled).toBe(false);
    expect(onReleased).not.toHaveBeenCalled();
  });

  it("hands the list back when the row stopped waiting (41196)", async () => {
    mocks.apiPost.mockRejectedValue(new ApiError(409, 41196, "conflict", "该发布尝试不在等待人工释放的状态"));
    const { onStaleList } = renderForm();

    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-not_applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "nothing was sent");
    await userEvent.click(submitButton());

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-refusal")).toBeTruthy());
    expect(screen.getByTestId("publish-attempt-release-refusal").dataset.branch).toBe("not_yours");
    expect(screen.getByTestId("publish-attempt-release-refusal-branch").textContent).toBe(
      "datasets.publish_attempt_release_refused_not_yours",
    );
    expect(onStaleList).toHaveBeenCalledTimes(1);
  });

  it("treats an unreadable engine as a read failure, not as a refusal (50200)", async () => {
    mocks.apiPost.mockRejectedValue(new ApiError(502, 50200, "bad gateway", "读取 RAGFlow 文档元数据失败"));
    const { onStaleList } = renderForm();

    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "retry me");
    await userEvent.click(submitButton());

    await waitFor(() => expect(screen.getByTestId("publish-attempt-release-refusal")).toBeTruthy());
    expect(screen.getByTestId("publish-attempt-release-refusal").dataset.branch).toBe("read_failed");
    // "I could not look" is not a verdict about the engine: the form stays usable as it is.
    expect(onStaleList).not.toHaveBeenCalled();
    expect(submitButton().disabled).toBe(false);
  });

  it("signs once per click", async () => {
    let release: (value: unknown) => void = () => {};
    mocks.apiPost.mockImplementation(
      () =>
        new Promise((resolve) => {
          release = resolve;
        }),
    );
    renderForm();

    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "one fact");
    const button = submitButton();
    await userEvent.click(button);
    await userEvent.click(button);
    await userEvent.click(button);

    // A second click while the first is in flight would be a second audit row for one fact.
    expect(mocks.apiPost).toHaveBeenCalledTimes(1);
    expect(button.disabled).toBe(true);
    release({ data: { data: echo() } });
    await waitFor(() => expect(submitButton().disabled).toBe(false));
  });

  it("offers nothing for a row it cannot address", async () => {
    renderForm(attempt({ id: undefined, logical_document_id: undefined }));
    // A complete answer is still not enough: without both ids there is no route to send it to, so
    // the form must not spend a request it knows will answer 404.
    await userEvent.click(screen.getByTestId("publish-attempt-release-choice-applied"));
    await userEvent.type(screen.getByTestId("publish-attempt-release-reason"), "checked RAGFlow");
    expect(submitButton().disabled).toBe(true);
    await userEvent.click(submitButton());
    expect(mocks.apiPost).not.toHaveBeenCalled();
  });
});

describe("PublishAttemptReleaseReceipt", () => {
  it("prints the actor the audit recorded, not the console's own name", () => {
    render(<PublishAttemptReleaseReceipt result={echo({ released_by: "proxy-session-7" })} onDismiss={vi.fn()} />);

    expect(screen.getByTestId("publish-attempt-release-receipt").dataset.resolution).toBe("applied");
    expect(screen.getByTestId("publish-attempt-release-receipt-resolution").textContent).toBe(
      "datasets.publish_attempt_release_receipt_resolution",
    );
    expect(screen.getByTestId("publish-attempt-release-receipt-phase").dataset.phase).toBe("applied");
    expect(screen.getByTestId("publish-attempt-release-receipt-attempt-state").textContent).toBe(
      "datasets.publish_attempt_release_receipt_attempt_state",
    );
    // The actor reaches the signature template as data — the console never substitutes its own.
    const signature = translateCalls.find((call) => call.key === "datasets.publish_attempt_release_receipt_signature");
    expect(signature?.options?.user).toBe("proxy-session-7");
    expect(screen.getByTestId("publish-attempt-release-receipt-signature").textContent).toBe(
      "datasets.publish_attempt_release_receipt_signature",
    );
    // `applied` without a restored status or a note is a commit — the declaration's whole point.
    expect(screen.getByTestId("publish-attempt-release-receipt-revision").textContent).toBe(
      "datasets.publish_attempt_release_receipt_revision_published",
    );
  });

  it("says what happened to the revision in the words the payload chose", () => {
    const { rerender } = render(
      <PublishAttemptReleaseReceipt
        result={echo({ resolution: "not_applied", observed_engine_phase: "not_applied", revision_status_restored: "draft" })}
        onDismiss={vi.fn()}
      />,
    );
    expect(screen.getByTestId("publish-attempt-release-receipt-revision").textContent).toBe(
      "datasets.publish_attempt_release_receipt_revision_restored",
    );

    rerender(
      <PublishAttemptReleaseReceipt
        result={echo({
          resolution: "not_applied",
          observed_engine_phase: "not_applied",
          revision_note: "the attempt does not record the revision's pre-publish status",
        })}
        onDismiss={vi.fn()}
      />,
    );
    // A revision that was deliberately left alone says so — silence would read as "restored".
    expect(screen.getByTestId("publish-attempt-release-receipt-revision").textContent).toBe(
      "datasets.publish_attempt_release_receipt_revision_note",
    );
    rerender(<PublishAttemptReleaseReceipt result={echo({ resolution: "applied" })} onDismiss={vi.fn()} />);
    expect(screen.getByTestId("publish-attempt-release-receipt-revision").textContent).toBe(
      "datasets.publish_attempt_release_receipt_revision_published",
    );
  });
});
