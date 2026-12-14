/**
 * RollbackVersionForm – the audited way back to a superseded revision (doc/411 M1 / N-02).
 *
 *   POST /logical-documents/:id/rollback   { version_id, reason, acknowledge_citations? }
 *
 * This is the console's half of a decision the server already owns: it collects a reason and,
 * when the revision is still cited, the operator's confirmation of **the number on screen**. It
 * publishes nothing by itself — the route goes through the one publish gate and answers `200`
 * (online now) or `202` (an intent is waiting for approval).
 *
 * Four rules, each with a test in RollbackVersionForm.test.tsx:
 *
 *   a. **The citation number is read, not assumed.** The count comes from the same
 *      `citation-impact` read the card next door uses, for this revision only. A refused survey
 *      prints its reason and *no number*: zeros under a refused survey would read as "nothing
 *      cited this", which is the opposite of what may be true. The dialog then leaves the
 *      decision to the server instead of asking for a confirmation of a number nobody saw.
 *   b. **`41201` re-reads the count and clears the tick.** The confirmation is about a number,
 *      so a stale one must not survive the refusal: the operator sees the new number and
 *      confirms *that*. Keeping the tick would let the same click confirm both numbers.
 *   c. **`41202` is a different surface.** The revision's source was removed by a scan, so the
 *      timeline is not the door — the removed-sources panel is, inside its observation window.
 *      The branch sentence says so; the server's sentence is printed under it verbatim.
 *   d. **The reason is the server's rule** (trimmed, 1–512, 400/40090), mirrored and never
 *      rewritten, exactly like the release form: a sentence silently shortened before it reaches
 *      an audit row is a second, invisible edit to evidence.
 */
import { useCallback, useEffect, useState } from "react";
import { useNotify, useTranslate } from "ra-core";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import type { CitationImpact } from "./citation-impact-types";
import type { DocumentVersionRow } from "./document-version-types";
import {
  ROLLBACK_REASON_MAX,
  rollbackAcknowledges,
  rollbackOutcome,
  rollbackReasonProblem,
  rollbackRefusalBranch,
  revisionCitationReading,
  type RollbackIntentEcho,
  type RollbackPublishEcho,
  type RollbackRefusalBranch,
} from "./rollback-types";

export const RollbackVersionForm = ({
  logicalDocumentID,
  row,
  onPublished,
  onHeld,
  onCancel,
}: {
  logicalDocumentID: string;
  row: DocumentVersionRow;
  /** The `200` payload, printed by the timeline's receipt — never rewritten here. */
  onPublished: (result: RollbackPublishEcho) => void;
  /** The `202` payload: the intent is recorded and waiting for a decision. */
  onHeld: (intent: RollbackIntentEcho) => void;
  onCancel: () => void;
}) => {
  const t = useTranslate();
  const notify = useNotify();
  const [impact, setImpact] = useState<CitationImpact | null>(null);
  const [impactRead, setImpactRead] = useState(false);
  const [reason, setReason] = useState("");
  const [acknowledged, setAcknowledged] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [refusal, setRefusal] = useState<{ branch: RollbackRefusalBranch; sentence: string } | null>(
    null,
  );

  const readCitations = useCallback(async () => {
    setImpactRead(false);
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<CitationImpact>>(
          `/logical-documents/${encodeURIComponent(logicalDocumentID)}/citation-impact`,
        ),
      );
      setImpact((data as CitationImpact | null) ?? null);
    } catch {
      // A failed read is not a refusal: the form says the number is unavailable and lets the
      // server decide (a). Swallowing it into a zero would be the exact defect (a) names.
      setImpact(null);
    } finally {
      setImpactRead(true);
    }
  }, [logicalDocumentID]);

  useEffect(() => {
    void readCitations();
  }, [readCitations]);

  const citations = impactRead ? revisionCitationReading(impact, row.id) : null;
  const needsAck = citations !== null && citations > 0;
  const problem = rollbackReasonProblem(reason);
  const disabled =
    submitting || problem !== "" || (needsAck && !acknowledged);

  const submit = async () => {
    if (disabled) return;
    setSubmitting(true);
    setRefusal(null);
    try {
      const data = await unwrap(
        api.post<ApiEnvelope<unknown>>(
          `/logical-documents/${encodeURIComponent(logicalDocumentID)}/rollback`,
          {
            version_id: row.id,
            reason: reason.trim(),
            acknowledge_citations: rollbackAcknowledges(citations, acknowledged),
          },
        ),
      );
      const outcome = rollbackOutcome(data);
      if (outcome.kind === "published") onPublished(outcome.result);
      else if (outcome.kind === "held") onHeld(outcome.intent);
      else {
        // The write may have happened in a shape this build does not know; a second click could
        // publish a second time, so the caller re-reads the list instead of inviting a retry.
        notify(t("logical_documents.rollback_unknown_answer"), { type: "info" });
        onCancel();
      }
    } catch (error) {
      const branch = error instanceof ApiError ? rollbackRefusalBranch(error.code) : "";
      const sentence =
        error instanceof ApiError ? error.displayMessage : t("logical_documents.rollback_failed");
      setRefusal({ branch, sentence });
      notify(sentence, { type: "error" });
      if (branch === "citations_stale") {
        // (b): the number moved, so the tick that confirmed the old one is void, and the dialog
        // re-reads instead of letting the same click confirm two different counts.
        setAcknowledged(false);
        void readCitations();
      }
    } finally {
      setSubmitting(false);
    }
  };

  const reasonId = `logical-document-rollback-reason-${row.id}`;

  return (
    <div
      className="mt-3 space-y-2 border-t pt-2"
      data-testid="logical-document-rollback-form"
      data-version={row.version}
    >
      <p className="text-xs text-muted-foreground" data-testid="logical-document-rollback-intro">
        {t("logical_documents.rollback_intro", { version: row.version })}
      </p>

      <div
        className="text-xs"
        data-testid="logical-document-rollback-citations"
        data-state={!impactRead ? "loading" : citations === null ? "unavailable" : citations > 0 ? "present" : "none"}
      >
        {!impactRead && (
          <span className="text-muted-foreground">
            {t("logical_documents.rollback_citations_loading")}
          </span>
        )}
        {impactRead && citations === null && (
          <span className="text-muted-foreground">
            {t("logical_documents.rollback_citations_unavailable")}
          </span>
        )}
        {impactRead && citations === 0 && (
          <span className="text-muted-foreground">
            {t("logical_documents.rollback_citations_none")}
          </span>
        )}
        {impactRead && citations !== null && citations > 0 && (
          <div className="space-y-1">
            <div data-testid="logical-document-rollback-citations-count">
              {t("logical_documents.rollback_citations_present", { citations })}
            </div>
            <label className="flex items-start gap-2" htmlFor={`${reasonId}-ack`}>
              <input
                id={`${reasonId}-ack`}
                type="checkbox"
                className="mt-0.5"
                checked={acknowledged}
                onChange={(event) => setAcknowledged(event.target.checked)}
                data-testid="logical-document-rollback-citations-ack"
              />
              <span>{t("logical_documents.rollback_citations_ack", { citations })}</span>
            </label>
          </div>
        )}
      </div>

      <label className="text-xs text-muted-foreground" htmlFor={reasonId}>
        {t("logical_documents.rollback_reason")}
      </label>
      <Textarea
        id={reasonId}
        rows={2}
        className="text-xs"
        value={reason}
        placeholder={t("logical_documents.rollback_reason_placeholder")}
        onChange={(event) => setReason(event.target.value)}
        data-testid="logical-document-rollback-reason"
      />
      <div className="text-xs text-muted-foreground" data-testid="logical-document-rollback-reason-hint">
        {t("logical_documents.rollback_reason_hint", { max: ROLLBACK_REASON_MAX })}
      </div>
      {problem !== "" && (
        <div className="text-xs text-destructive" data-testid="logical-document-rollback-reason-problem">
          {t(`logical_documents.rollback_${problem}`, { max: ROLLBACK_REASON_MAX })}
        </div>
      )}

      {refusal && (
        <div
          className="space-y-1 text-xs text-destructive"
          data-testid="logical-document-rollback-refusal"
          data-branch={refusal.branch}
        >
          {refusal.branch !== "" && (
            <div data-testid="logical-document-rollback-refusal-branch">
              {t(`logical_documents.rollback_refused_${refusal.branch}`)}
            </div>
          )}
          {/* The server's sentence, verbatim: it names the door that does exist. */}
          <div data-testid="logical-document-rollback-refusal-sentence">{refusal.sentence}</div>
        </div>
      )}

      <div className="flex flex-wrap items-center gap-2">
        <Button
          type="button"
          size="sm"
          disabled={disabled}
          onClick={() => void submit()}
          data-testid="logical-document-rollback-submit"
        >
          {submitting
            ? t("logical_documents.rollback_submitting")
            : t("logical_documents.rollback_submit")}
        </Button>
        <Button
          type="button"
          size="sm"
          variant="ghost"
          disabled={submitting}
          onClick={onCancel}
          data-testid="logical-document-rollback-cancel"
        >
          {t("logical_documents.rollback_cancel")}
        </Button>
      </div>
    </div>
  );
};
