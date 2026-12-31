import { useState } from "react";
import { useSendControl } from "~/client";
import type { PendingReviewItem } from "~/client";

export function ReviewBanner({
  review,
  landing,
  mode,
}: {
  review: PendingReviewItem;
  landing?: string;
  mode?: string;
}) {
  const { mutate: send, isPending, error, reset } = useSendControl();
  const [showFeedback, setShowFeedback] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [activeAction, setActiveAction] = useState<"merge" | "reject" | "request-changes" | null>(
    null,
  );
  const prReview = review.review_kind === "pr" || Boolean(review.pr_url);
  const prTag = review.pr_number ? `PR #${review.pr_number}` : "OPEN PR";

  function dispatch(
    action: "merge" | "reject" | "request-changes",
    payload: Parameters<typeof send>[0],
  ) {
    reset?.();
    setActiveAction(action);
    send(payload, {
      onSettled: () => setActiveAction(null),
    });
  }

  function handleMerge() {
    dispatch("merge", { action: "merge", order_id: review.order_id });
  }

  function handleReject() {
    dispatch("reject", { action: "reject", order_id: review.order_id });
  }

  function handleRequestChanges() {
    if (!showFeedback) {
      setShowFeedback(true);
      return;
    }
    dispatch("request-changes", {
      action: "request-changes",
      order_id: review.order_id,
      prompt: feedback,
    });
    setShowFeedback(false);
    setFeedback("");
  }

  const busy = isPending || activeAction !== null;
  let requestChangesLabel = "REQUEST CHANGES";
  if (activeAction === "request-changes") {
    requestChangesLabel = "SENDING…";
  } else if (showFeedback) {
    requestChangesLabel = "SEND";
  }

  let mergeLabel = "MERGE";
  if (activeAction === "merge") {
    mergeLabel = prReview ? "MERGING PR…" : landing === "pr" ? "OPENING PR…" : "MERGING…";
  } else if (prReview) {
    mergeLabel = "MERGE PR";
  } else if (landing === "pr") {
    mergeLabel = mode === "auto" ? "OVERRIDE & MERGE PR" : "OVERRIDE & OPEN PR";
  }

  return (
    <div className="border-l-2 border-accent p-4 bg-accent/5 mx-4 mb-2">
      <div className="flex items-center gap-3 text-xs font-display font-bold uppercase tracking-wider text-accent mb-1">
        <span>{prReview ? "Open PR — ready to merge" : "Ready for review"}</span>
        {prReview && review.pr_url && (
          <a
            href={review.pr_url}
            target="_blank"
            rel="noreferrer"
            className="review-pr-link"
          >
            {prTag} ↗
          </a>
        )}
      </div>
      {review.reason && (
        <div className="text-xs font-body text-neutral-400 mb-3">{review.reason}</div>
      )}
      {error && (
        <div role="alert" className="text-xs font-mono text-red mb-3">
          {error.message}
        </div>
      )}

      {showFeedback && (
        <div className="mb-3">
          <input
            id="review-banner-feedback"
            name="review-banner-feedback"
            type="text"
            className="w-full px-2 py-1.5 font-body text-xs border border-border-subtle bg-transparent text-text-primary outline-none focus:border-accent"
            placeholder="What needs to change?"
            value={feedback}
            onChange={(e) => setFeedback(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") {
                handleRequestChanges();
              }
              if (e.key === "Escape") {
                setShowFeedback(false);
              }
            }}
            autoFocus
          />
        </div>
      )}

      <div className="flex gap-2">
        <button
          type="button"
          onClick={handleMerge}
          disabled={busy}
          className="font-body font-bold uppercase text-[10px] tracking-wider px-3 py-1.5 bg-green text-black"
        >
          {mergeLabel}
        </button>
        <button
          type="button"
          onClick={handleReject}
          disabled={busy}
          className="font-body font-bold uppercase text-[10px] tracking-wider px-3 py-1.5 bg-red text-white"
        >
          {activeAction === "reject"
            ? prReview
              ? "CLOSING PR…"
              : "REJECTING…"
            : prReview
              ? "CLOSE PR"
              : "REJECT"}
        </button>
        <button
          type="button"
          onClick={handleRequestChanges}
          disabled={busy}
          className="font-body font-bold uppercase text-[10px] tracking-wider px-3 py-1.5 border border-accent text-accent"
        >
          {requestChangesLabel}
        </button>
      </div>
    </div>
  );
}
