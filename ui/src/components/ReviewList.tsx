import { useState } from "react";
import { useSuspenseSnapshot, useSendControl, useReviewDiff } from "~/client";
import type { PendingReviewItem } from "~/client";
import { DiffViewer } from "./DiffViewer";

function isPRReview(review: PendingReviewItem): boolean {
  return review.review_kind === "pr" || Boolean(review.pr_url);
}

function prLabel(review: PendingReviewItem): string {
  return review.pr_number ? `PR #${review.pr_number}` : "Open PR";
}

function primaryActionLabels(
  review: PendingReviewItem,
  landing?: string,
  mode?: string,
): { idle: string; busy: string } {
  if (isPRReview(review)) {
    return { idle: "Merge PR", busy: "Merging PR…" };
  }
  if (landing === "pr") {
    if (mode === "auto") {
      return { idle: "Override & Merge PR", busy: "Merging PR…" };
    }
    return { idle: "Override & Open PR", busy: "Opening PR…" };
  }
  return { idle: "Approve & Merge", busy: "Merging…" };
}

function ReviewReport({ review }: { review: PendingReviewItem }) {
  const { data, isLoading, error } = useReviewDiff(review.order_id);
  const prReview = isPRReview(review);

  return (
    <main className="review-report">
      <header className="feed-header">
        <div className="feed-title">
          {prReview ? "PR Review:" : "Quality Review:"}{" "}
          <span className="review-session-name">{review.order_id}</span>
          {prReview ? (
            <span className="feed-badge badge-task">OPEN PR</span>
          ) : (
            review.task_key && <span className="feed-badge badge-task">{review.task_key}</span>
          )}
          {prReview && review.pr_url && (
            <a
              href={review.pr_url}
              target="_blank"
              rel="noreferrer"
              className="review-pr-link"
            >
              {prLabel(review)} ↗
            </a>
          )}
        </div>
        {review.session_id && <span className="review-header-session">{review.session_id}</span>}
      </header>

      {review.reason && (
        <div className="review-reason-banner" role="status">
          <div className="review-reason-label">{prReview ? "Quality Verdict" : "Review Notes"}</div>
          <div className="review-reason-text">{review.reason}</div>
        </div>
      )}

      <section className="review-section">
        <h2 className="review-section-title">
          {prReview ? "Pull Request Diff" : "Generated Diff"}
        </h2>
        <DiffViewer
          diff={data?.diff ?? ""}
          stat={data?.stat ?? ""}
          isLoading={isLoading}
          error={error?.message}
        />
      </section>
    </main>
  );
}

function ReviewActions({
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
  const prReview = isPRReview(review);
  const primary = primaryActionLabels(review, landing, mode);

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

  function handleRequestChanges() {
    if (!showFeedback) {
      setShowFeedback(true);
      return;
    }
    if (feedback.trim()) {
      dispatch("request-changes", {
        action: "request-changes",
        order_id: review.order_id,
        prompt: feedback,
      });
      setShowFeedback(false);
      setFeedback("");
    }
  }

  function handleReject() {
    dispatch("reject", { action: "reject", order_id: review.order_id });
  }

  const busy = isPending || activeAction !== null;
  let requestChangesLabel = "Request Changes";
  if (activeAction === "request-changes") {
    requestChangesLabel = "Sending…";
  } else if (showFeedback) {
    requestChangesLabel = "Send";
  }

  return (
    <aside className="context-panel">
      <div className="context-header">Review Actions</div>

      <div className="review-actions-body">
        {prReview && review.pr_url && (
          <div className="review-meta-item">
            <span className="review-meta-label">Pull Request</span>
            <a
              href={review.pr_url}
              target="_blank"
              rel="noreferrer"
              className="review-meta-value review-pr-link"
            >
              {prLabel(review)} ↗
            </a>
          </div>
        )}
        {prReview && review.pr_branch && (
          <div className="review-meta-item">
            <span className="review-meta-label">Branch</span>
            <span className="review-meta-value">{review.pr_branch}</span>
          </div>
        )}
        {review.skill && (
          <div className="review-meta-item">
            <span className="review-meta-label">Skill</span>
            <span className="review-meta-value">{review.skill}</span>
          </div>
        )}
        {review.model && (
          <div className="review-meta-item">
            <span className="review-meta-label">Model</span>
            <span className="review-meta-value">{review.model}</span>
          </div>
        )}
        {!prReview && review.worktree_name && (
          <div className="review-meta-item">
            <span className="review-meta-label">Worktree</span>
            <span className="review-meta-value">{review.worktree_name}</span>
          </div>
        )}
      </div>

      <div style={{ flex: 1 }} />

      <div className="review-action-footer">
        {error && (
          <div
            role="alert"
            style={{
              padding: "8px 10px",
              borderLeft: "2px solid var(--color-red)",
              background: "rgba(239, 68, 68, 0.08)",
              color: "var(--color-red)",
              fontFamily: "var(--font-mono)",
              fontSize: 11,
              wordBreak: "break-word",
            }}
          >
            {error.message}
          </div>
        )}
        {showFeedback && (
          <input
            id="review-feedback"
            name="review-feedback"
            type="text"
            className="review-feedback-input"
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
        )}
        <button
          type="button"
          className="review-action-btn review-action-primary"
          onClick={handleMerge}
          disabled={busy}
        >
          {activeAction === "merge" ? primary.busy : primary.idle}
        </button>
        <div className="review-action-row">
          <button
            type="button"
            className="review-action-btn review-action-outline"
            onClick={handleRequestChanges}
            disabled={busy}
          >
            {requestChangesLabel}
          </button>
          <button
            type="button"
            className="review-action-btn review-action-danger"
            onClick={handleReject}
            disabled={busy}
          >
            {activeAction === "reject"
              ? prReview
                ? "Closing PR…"
                : "Dismissing…"
              : prReview
                ? "Close PR & Dismiss"
                : "Dismiss Order"}
          </button>
        </div>
      </div>
    </aside>
  );
}

function EmptyReviews({ landing }: { landing?: string }) {
  return (
    <>
      <main className="review-report">
        <header className="feed-header">
          <div className="feed-title">Reviews</div>
        </header>
        <div className="review-empty">
          {landing === "pr"
            ? "No pending reviews. Open GitHub PRs awaiting merge and blocked quality reviews appear here."
            : "No pending reviews. Completed sessions in supervised mode appear here for review."}
        </div>
      </main>
      <aside className="context-panel">
        <div className="context-header">Review Actions</div>
      </aside>
    </>
  );
}

export function ReviewList() {
  const { data: snapshot } = useSuspenseSnapshot();
  const reviews = snapshot.pending_reviews ?? [];
  const [selectedIdx, setSelectedIdx] = useState(0);

  if (reviews.length === 0) {
    return (
      <div className="grid grid-cols-[1fr_300px] h-full overflow-hidden">
        <EmptyReviews landing={snapshot.landing} />
      </div>
    );
  }

  const activeIdx = selectedIdx >= 0 && selectedIdx < reviews.length ? selectedIdx : 0;
  const review = reviews[activeIdx];
  if (!review) {
    return (
      <div className="grid grid-cols-[1fr_300px] h-full overflow-hidden">
        <EmptyReviews landing={snapshot.landing} />
      </div>
    );
  }

  return (
    <div
      className={`grid grid-cols-[1fr_300px] h-full overflow-hidden${
        reviews.length > 1 ? " grid-rows-[auto_1fr]" : ""
      }`}
    >
      {reviews.length > 1 && (
        <div className="review-tab-bar" role="tablist">
          {reviews.map((r, i) => (
            <button
              key={r.order_id}
              type="button"
              role="tab"
              aria-selected={i === activeIdx}
              className={`review-tab ${i === activeIdx ? "active" : ""}`}
              onClick={() => setSelectedIdx(i)}
            >
              {isPRReview(r) && r.pr_number
                ? `PR #${r.pr_number} · ${r.order_id}`
                : r.title || r.task_key || r.order_id}
            </button>
          ))}
        </div>
      )}
      <ReviewReport review={review} />
      <ReviewActions review={review} landing={snapshot.landing} mode={snapshot.mode} />
    </div>
  );
}
