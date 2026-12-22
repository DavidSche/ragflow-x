/**
 * PublishAttemptReleaseForm – the audited exit of a stuck publish (D5, doc/366 §11.4).
 *
 *   POST /logical-documents/:id/publish-attempts/:attemptId/resolution   { resolution, reason }
 *
 * Why this form exists: the attempt panel next door can show that a row is stuck and that only a
 * human can move it, but until now the only way to move it was `curl`. The row keeps the
 * document's partial unique index occupied, so "shown but not releasable" is a dead end with a
 * nicer font.
 *
 * Six rules, each with a test in PublishAttemptReleaseForm.test.tsx:
 *
 *   a. **A declaration is never defaulted.** Both options start unselected, and submit stays
 *      disabled until one is chosen. Pre-selecting `applied` would turn "I am not sure" into a
 *      statement of fact — and this form's whole output is a statement of fact about an engine.
 *   b. **The reason is required, and its length is the server's rule** (trimmed, 1–512,
 *      `400/40090`). The check here is not a second derivation: it is why nobody learns the rule
 *      by watching a request be refused. It never rewrites the text to fit — if the two ever
 *      disagree, the server wins and the operator's sentence is what gets refused.
 *   c. **One click is one signature.** Submit locks while the request is in flight; a double
 *      submission would be a second audit row claiming the same fact.
 *   d. **The two `409`s have two remedies** (`releaseRefusalBranch`): `41196` means this row is no
 *      longer waiting for anyone, so the form hands the list back to be re-read; `41197` means
 *      the engine disagrees with the declaration and *nothing was written*, so the typed sentence
 *      survives while the person goes to look at RAGFlow. A `502` is not a refusal at all — "I
 *      could not look" is answered by retrying, not by rephrasing.
 *   e. **The form does not decide anything about the engine.** It sends two words and a sentence
 *      and prints what came back. Every proof (`applied` needs the metadata *and* a served
 *      document) lives in the service, so a console and a worker can never accept different
 *      evidence for the same claim.
 *   f. **The receipt is the server's, not the console's** — see `PublishAttemptReleaseReceipt`.
 */
import { useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import {
  PUBLISH_ATTEMPT_REASON_MAX,
  PUBLISH_ATTEMPT_RESOLUTIONS,
  provablePhase,
  provablePhaseLabelKey,
  releaseReasonProblem,
  releaseRefusalBranch,
  resolutionExplainKey,
  resolutionLabelKey,
  type PublishAttemptItem,
  type PublishAttemptReleaseRefusalBranch,
  type PublishAttemptResolution,
  type PublishAttemptResolutionEcho,
} from "./publish-attempt-types";

export const PublishAttemptReleaseForm = ({
  item,
  onReleased,
  onStaleList,
  onCancel,
  scopePath,
}: {
  item: PublishAttemptItem;
  /** The payload as it arrived: the panel prints it, this form never rewrites it. */
  onReleased: (result: PublishAttemptResolutionEcho) => void;
  /** `41196` — the row moved on, so the list on screen is now a claim nobody supports. */
  onStaleList: () => void;
  onCancel: () => void;
  /** Cross-workspace write scope for the document route; identity when omitted. */
  scopePath?: (path: string) => string;
}) => {
  const t = useTranslate();
  const notify = useNotify();
  const [resolution, setResolution] = useState<PublishAttemptResolution | "">("");
  const [reason, setReason] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [refusal, setRefusal] = useState<{ branch: PublishAttemptReleaseRefusalBranch; sentence: string } | null>(
    null,
  );

  const problem = releaseReasonProblem(reason);
  // A row without both ids cannot be addressed at all; the route would answer 404, so the form
  // says nothing and offers nothing rather than sending a request it knows is unaddressable.
  const addressable = Boolean(item.logical_document_id && item.id);
  const disabled = resolution === "" || problem !== "" || submitting || !addressable;
  const reasonId = `publish-attempt-release-reason-${item.id ?? "row"}`;

  const submit = async () => {
    if (disabled) return;
    const trimmed = reason.trim();
    setSubmitting(true);
    setRefusal(null);
    try {
      const path = scopePath ?? ((value: string) => value);
      const result = await unwrap(
        api.post<ApiEnvelope<PublishAttemptResolutionEcho>>(
          path(
            `/logical-documents/${encodeURIComponent(item.logical_document_id as string)}/publish-attempts/${encodeURIComponent(
              item.id as string,
            )}/resolution`,
          ),
          { resolution, reason: trimmed },
        ),
      );
      onReleased(result);
    } catch (error) {
      const branch = error instanceof ApiError ? releaseRefusalBranch(error.code) : "";
      const sentence = error instanceof ApiError ? error.displayMessage : t("datasets.publish_attempt_release_failed");
      setRefusal({ branch, sentence });
      notify(sentence, { type: "error" });
      // d: only this code means "the row is gone from the list you are looking at".
      if (branch === "not_yours") onStaleList();
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="mt-2 space-y-2 border-t pt-2" data-testid="publish-attempt-release-form">
      <p className="text-xs text-muted-foreground" data-testid="publish-attempt-release-intro">
        {t("datasets.publish_attempt_release_intro")}
      </p>
      <fieldset className="space-y-1">
        <legend className="text-xs font-medium">{t("datasets.publish_attempt_release_choice_legend")}</legend>
        {PUBLISH_ATTEMPT_RESOLUTIONS.map((value) => (
          <label key={value} className="flex items-start gap-2 text-xs" htmlFor={`publish-attempt-release-${value}-${item.id ?? "row"}`}>
            <input
              id={`publish-attempt-release-${value}-${item.id ?? "row"}`}
              type="radio"
              className="mt-1"
              name={`publish-attempt-release-${item.id ?? "row"}`}
              value={value}
              checked={resolution === value}
              onChange={() => setResolution(value)}
              data-testid={`publish-attempt-release-choice-${value}`}
            />
            <span>
              <span className="font-medium">{t(resolutionLabelKey(value), { _: value })}</span>
              <span className="block text-muted-foreground">{t(resolutionExplainKey(value))}</span>
            </span>
          </label>
        ))}
      </fieldset>
      <label className="text-xs text-muted-foreground" htmlFor={reasonId}>
        {t("datasets.publish_attempt_release_reason")}
      </label>
      <Textarea
        id={reasonId}
        rows={2}
        className="text-xs"
        value={reason}
        placeholder={t("datasets.publish_attempt_release_reason_placeholder")}
        onChange={(event) => setReason(event.target.value)}
        data-testid="publish-attempt-release-reason"
      />
      <div className="text-xs text-muted-foreground" data-testid="publish-attempt-release-reason-hint">
        {t("datasets.publish_attempt_release_reason_hint", { max: PUBLISH_ATTEMPT_REASON_MAX })}
      </div>
      {problem === "reason_too_long" && (
        <div className="text-xs text-destructive" data-testid="publish-attempt-release-reason-problem">
          {t("datasets.publish_attempt_release_reason_too_long", { max: PUBLISH_ATTEMPT_REASON_MAX })}
        </div>
      )}
      {refusal && (
        <div
          className="space-y-1 text-xs text-destructive"
          data-testid="publish-attempt-release-refusal"
          data-branch={refusal.branch}
        >
          {refusal.branch !== "" && (
            <div data-testid="publish-attempt-release-refusal-branch">
              {t(`datasets.publish_attempt_release_refused_${refusal.branch}`)}
            </div>
          )}
          {/* The server's sentence, verbatim: it names the door that does exist. */}
          <div data-testid="publish-attempt-release-refusal-sentence">{refusal.sentence}</div>
        </div>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          size="sm"
          disabled={disabled}
          onClick={() => void submit()}
          data-testid="publish-attempt-release-submit"
        >
          {submitting ? t("datasets.publish_attempt_release_submitting") : t("datasets.publish_attempt_release_submit")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={submitting}
          onClick={onCancel}
          data-testid="publish-attempt-release-cancel"
        >
          {t("datasets.publish_attempt_release_cancel")}
        </Button>
      </div>
    </div>
  );
};

/**
 * What the release actually wrote. Every field is printed from the response, including the actor
 * (`released_by`) — the console's own identity is "who I believe I am", and a receipt that prints
 * that can stay green while the audit row names someone else (a proxy, an impersonated session).
 * The revision line has three spellings because the payload distinguishes three outcomes: a
 * restored status, a note explaining why the revision was left alone, and — for `applied` — a
 * commit, which is the whole point of the declaration.
 */
export const PublishAttemptReleaseReceipt = ({
  result,
  onDismiss,
}: {
  result: PublishAttemptResolutionEcho;
  onDismiss: () => void;
}) => {
  const t = useTranslate();
  const resolution = (result.resolution ?? "").trim();
  const phase = provablePhase(result.observed_engine_phase);
  const restored = (result.revision_status_restored ?? "").trim();
  const note = (result.revision_note ?? "").trim();
  const attemptState = (result.attempt?.state ?? "").trim();
  return (
    <div
      className="rounded-md border border-dashed p-2 text-xs"
      data-testid="publish-attempt-release-receipt"
      data-resolution={resolution}
    >
      <div className="font-medium">{t("datasets.publish_attempt_release_receipt_title")}</div>
      <div data-testid="publish-attempt-release-receipt-resolution">
        {t("datasets.publish_attempt_release_receipt_resolution", {
          resolution: t(resolutionLabelKey(resolution), { _: resolution }),
        })}
      </div>
      <div data-testid="publish-attempt-release-receipt-phase" data-phase={phase}>
        {t("datasets.publish_attempt_release_receipt_phase", { phase: t(provablePhaseLabelKey(phase), { _: phase }) })}
      </div>
      {attemptState !== "" && (
        <div data-testid="publish-attempt-release-receipt-attempt-state">
          {t("datasets.publish_attempt_release_receipt_attempt_state", { state: attemptState })}
        </div>
      )}
      <div data-testid="publish-attempt-release-receipt-signature">
        {t("datasets.publish_attempt_release_receipt_signature", {
          user: result.released_by || "-",
          time: result.resolved_at ? new Date(result.resolved_at).toLocaleString() : "-",
        })}
      </div>
      {restored !== "" && (
        <div data-testid="publish-attempt-release-receipt-revision">{t("datasets.publish_attempt_release_receipt_revision_restored", { status: restored })}</div>
      )}
      {restored === "" && note !== "" && (
        <div data-testid="publish-attempt-release-receipt-revision">{t("datasets.publish_attempt_release_receipt_revision_note", { note })}</div>
      )}
      {restored === "" && note === "" && resolution === "applied" && (
        <div data-testid="publish-attempt-release-receipt-revision">
          {t("datasets.publish_attempt_release_receipt_revision_published")}
        </div>
      )}
      <div className="mt-1">
        <button
          type="button"
          className="underline hover:text-foreground"
          onClick={onDismiss}
          data-testid="publish-attempt-release-receipt-dismiss"
        >
          {t("datasets.publish_attempt_release_receipt_dismiss")}
        </button>
      </div>
    </div>
  );
};
