/**
 * CitationImpactCard – the citation half of doc/306 §8.7, read from
 * `GET /api/v1/logical-documents/:id/citation-impact` (doc/374).
 *
 * The question the card answers is the one an approver actually asks before replacing a
 * revision: *if I publish this, which saved answers are still quoting the old text?* So the
 * card is deliberately not a statistic — it says the number of citations that no longer
 * quote the online revision, then lists the revisions and the chats, so the reader can see
 * which assistant and how long ago.
 *
 * Three rules, each with a test in CitationImpactCard.test.tsx:
 *   a. `unavailable` prints the reason and no numbers. A refused survey reports zeros and
 *      zeros here would read as "nothing cited it" — the opposite conclusion.
 *   b. `totals` come from the server's document-level aggregate; the revision lines are
 *      printed as lines. When the two disagree the card says so instead of choosing.
 *   c. a null `last_cited_at` prints "never cited", never `1970-01-01` and never "0s ago".
 */
import { useCallback, useEffect, useState } from "react";
import { useNotify, useParams, useTranslate } from "ra-core";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { RefreshCw } from "lucide-react";
import { api, ApiError, unwrap, type ApiEnvelope } from "@/lib/api";
import { useVisibleReload } from "@/lib/page-freshness";
import {
  IMPACT_REASONS,
  chatImpactLabel,
  citationImpactVerdict,
  citationSumMatches,
  impactOffline,
  impactTimestamp,
  impactTotals,
  isRevisionOnline,
  revisionCitationSum,
  type CitationImpact,
} from "./citation-impact-types";

const VERDICT_TESTID: Record<string, string> = {
  unavailable: "citation-impact-unavailable",
  no_citations: "citation-impact-none",
  offline_citations: "citation-impact-offline",
  all_online: "citation-impact-all-online",
};

export const CitationImpactCard = ({ logicalDocumentID }: { logicalDocumentID?: string }) => {
  const params = useParams<{ id?: string }>();
  const t = useTranslate();
  const notify = useNotify();
  const documentID = logicalDocumentID ?? params?.id ?? "";
  const [impact, setImpact] = useState<CitationImpact | null>(null);
  const [failed, setFailed] = useState(false);

  const load = useCallback(async () => {
    if (!documentID) return;
    setFailed(false);
    try {
      const data = await unwrap(
        api.get<ApiEnvelope<CitationImpact>>(
          `/logical-documents/${encodeURIComponent(documentID)}/citation-impact`,
        ),
      );
      setImpact((data as CitationImpact | null) ?? null);
    } catch (error) {
      setFailed(true);
      setImpact(null);
      if (error instanceof ApiError) notify(error.displayMessage, { type: "error" });
    }
  }, [documentID, notify]);

  useEffect(() => {
    void load();
  }, [load]);
  // doc/383: nothing on this card moves on its own, so there is no timer — but the revision this card
  // describes *can* be published, superseded or re-parsed from another tab, and coming back to this
  // one is the moment the operator asks whether it happened. One read per return, none while hidden.
  useVisibleReload(load);

  if (!documentID) return null;

  const verdict = impact ? citationImpactVerdict(impact) : null;
  const totals = impact ? impactTotals(impact) : null;
  const offline = impact ? impactOffline(impact) : null;
  const revisions = impact?.revisions ?? [];
  const chats = impact?.chats ?? [];

  const verdictText = () => {
    if (!impact || verdict === null) return "";
    switch (verdict) {
      case "unavailable": {
        // An unknown reason is printed verbatim: a word this build does not know is still a
        // fact the backend asserted (same rule as the revision timeline's stages).
        const reason = impact.reason ?? "";
        if ((IMPACT_REASONS as readonly string[]).includes(reason)) {
          return t("logical_documents.citation_impact_unavailable", {
            reason: t(`logical_documents.citation_impact_reason_${reason}`),
          });
        }
        return t("logical_documents.citation_impact_unavailable", { reason });
      }
      case "no_citations":
        return t("logical_documents.citation_impact_none");
      case "offline_citations":
        return t("logical_documents.citation_impact_offline", {
          citations: offline?.citations ?? 0,
          revisions: offline?.revisions ?? 0,
        });
      default:
        return t("logical_documents.citation_impact_all_online", {
          citations: totals?.citations ?? 0,
        });
    }
  };

  return (
    <Card data-testid="citation-impact-card" data-status={impact?.status ?? "loading"}>
      <CardHeader className="pb-2">
        <CardTitle className="flex items-center gap-2 text-sm">
          {t("logical_documents.citation_impact")}
          <button
            type="button"
            className="inline-flex items-center gap-1 text-xs underline"
            onClick={() => void load()}
            data-testid="citation-impact-refresh"
          >
            <RefreshCw className="size-3" aria-hidden />
            {t("logical_documents.retry")}
          </button>
        </CardTitle>
      </CardHeader>
      <CardContent className="space-y-2 text-xs">
        {failed && (
          <div className="text-destructive" data-testid="citation-impact-error">
            {t("logical_documents.citation_impact_load_failed")}
          </div>
        )}
        {!failed && impact === null && <Skeleton className="h-16 w-full" />}
        {!failed && impact !== null && verdict !== null && (
          <>
            {/* The sentence first: a reader who stops here still got the answer, and an
                unavailable survey stops here with a reason instead of a wall of zeros. */}
            <div
              data-testid={VERDICT_TESTID[verdict]}
              data-verdict={verdict}
              className={
                verdict === "offline_citations"
                  ? "text-amber-600 dark:text-amber-400"
                  : "text-muted-foreground"
              }
            >
              {verdictText()}
            </div>
            <div className="text-muted-foreground" data-testid="citation-impact-hint">
              {t("logical_documents.citation_impact_hint")}
            </div>

            {verdict !== "unavailable" && (
              <div className="font-mono" data-testid="citation-impact-totals">
                {t("logical_documents.citation_impact_totals", {
                  citations: totals?.citations ?? 0,
                  sessions: totals?.sessions ?? 0,
                  chats: totals?.chats ?? 0,
                })}
              </div>
            )}
            {verdict !== "unavailable" && !citationSumMatches(impact) && (
              <div className="text-destructive" data-testid="citation-impact-sum-mismatch">
                {t("logical_documents.citation_impact_sum_mismatch", {
                  sum: revisionCitationSum(impact),
                  total: totals?.citations ?? 0,
                })}
              </div>
            )}

            {verdict !== "unavailable" && revisions.length > 0 && (
              <div className="overflow-x-auto">
                <table className="w-full text-left">
                  <thead className="text-muted-foreground">
                    <tr>
                      <th className="py-1 pr-3 font-medium">
                        {t("logical_documents.citation_impact_revision")}
                      </th>
                      <th className="py-1 pr-3 font-medium">
                        {t("logical_documents.citation_impact_revision_state")}
                      </th>
                      <th className="py-1 pr-3 font-medium">
                        {t("logical_documents.citation_impact_citations")}
                      </th>
                      <th className="py-1 pr-3 font-medium">
                        {t("logical_documents.citation_impact_sessions")}
                      </th>
                      <th className="py-1 pr-3 font-medium">
                        {t("logical_documents.citation_impact_last_cited")}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {revisions.map((row) => {
                      const online = isRevisionOnline(row);
                      const citedAt = impactTimestamp(row.last_cited_at);
                      return (
                        <tr
                          key={row.version_id ?? `v${row.version}`}
                          data-testid="citation-impact-revision-row"
                          data-version={row.version}
                          data-online={online ? "true" : "false"}
                        >
                          <td className="py-1 pr-3 font-mono">
                            v{row.version}
                            {row.status ? ` · ${row.status}` : ""}
                          </td>
                          <td className="py-1 pr-3">
                            <Badge variant={online ? "default" : "outline"}>
                              {online
                                ? t("logical_documents.citation_impact_online")
                                : t("logical_documents.citation_impact_offline_badge")}
                            </Badge>
                          </td>
                          <td className="py-1 pr-3 font-mono" data-testid="citation-impact-revision-citations">
                            {row.citations ?? 0}
                          </td>
                          <td className="py-1 pr-3 font-mono">{row.sessions ?? 0}</td>
                          <td className="py-1 pr-3 font-mono" data-produced={Boolean(citedAt)}>
                            {citedAt ?? (
                              <span className="text-muted-foreground">
                                {t("logical_documents.citation_impact_never_cited")}
                              </span>
                            )}
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}

            {verdict !== "unavailable" && (
              <div data-testid="citation-impact-chats">
                <div className="font-medium">{t("logical_documents.citation_impact_chats")}</div>
                {chats.length === 0 ? (
                  <div className="text-muted-foreground" data-testid="citation-impact-no-chats">
                    {t("logical_documents.citation_impact_no_chats")}
                  </div>
                ) : (
                  <ul className="space-y-0.5">
                    {chats.map((chat) => (
                      <li
                        key={chat.chat_id}
                        data-testid="citation-impact-chat-row"
                        data-chat-id={chat.chat_id}
                        className="flex flex-wrap gap-2"
                      >
                        {/* `chatImpactLabel` prefers the name and falls back to the id: the
                            shadow can be gone while its citation evidence remains. */}
                        <span>{chatImpactLabel(chat)}</span>
                        <span className="font-mono text-muted-foreground">
                          {chat.citations ?? 0} · {chat.sessions ?? 0}
                        </span>
                        <span className="text-muted-foreground">
                          {impactTimestamp(chat.last_cited_at) ??
                            t("logical_documents.citation_impact_never_cited")}
                        </span>
                      </li>
                    ))}
                  </ul>
                )}
                {impact.chats_truncated && (
                  <div className="text-muted-foreground" data-testid="citation-impact-chats-truncated">
                    {t("logical_documents.citation_impact_chats_truncated", {
                      count: chats.length,
                    })}
                  </div>
                )}
              </div>
            )}
          </>
        )}
      </CardContent>
    </Card>
  );
};
