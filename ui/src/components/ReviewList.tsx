import { useState } from "react";
import { useSuspenseSnapshot, useSendControl, useReviewDiff } from "~/client";
import type { PendingReviewItem } from "~/client";
import { DiffViewer } from "./DiffViewer";

function ReviewReport({ review }: { review: PendingReviewItem }) {
  const { data, isLoading, error } = useReviewDiff(review.order_id);

  return (
    <main className="review-report">
      <header className="feed-header">
        <div className="feed-title">
          Quality Review:{" "}
          <span className="review-session-name">{review.order_id}</span>
          {review.task_key && <span className="feed-badge badge-task">{review.task_key}</span>}
        </div>
        {review.session_id && <span className="review-header-session">{review.session_id}</span>}
      </header>

      {review.reason && (
        <div className="review-reason-banner" role="status">
          <div className="review-reason-label">Review Notes</div>
          <div className="review-reason-text">{review.reason}</div>
        </div>
      )}

      <section className="review-section">
        <h2 className="review-section-title">Generated Diff</h2>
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

function ReviewActions({ review }: { review: PendingReviewItem }) {
  const { mutate: send, isPending, error, reset } = useSendControl();
  const [showFeedback, setShowFeedback] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [activeAction, setActiveAction] = useState<"merge" | "reject" | "request-changes" | null>(
    null,
  );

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
        {review.worktree_name && (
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
          {activeAction === "merge" ? "Merging…" : "Approve & Merge"}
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
            {activeAction === "reject" ? "Dismissing…" : "Dismiss Order"}
          </button>
        </div>
      </div>
    </aside>
  );
}

function EmptyReviews() {
  return (
    <>
      <main className="review-report">
        <header className="feed-header">
          <div className="feed-title">Reviews</div>
        </header>
        <div className="review-empty">
          No pending reviews. Completed sessions in supervised mode appear here for review.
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
        <EmptyReviews />
      </div>
    );
  }

  const activeIdx = selectedIdx >= 0 && selectedIdx < reviews.length ? selectedIdx : 0;
  const review = reviews[activeIdx];
  if (!review) {
    return (
      <div className="grid grid-cols-[1fr_300px] h-full overflow-hidden">
        <EmptyReviews />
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
              {r.title || r.task_key || r.order_id}
            </button>
          ))}
        </div>
      )}
      <ReviewReport review={review} />
      <ReviewActions review={review} />
    </div>
  );
}
