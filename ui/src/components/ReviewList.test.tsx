import { fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ReviewList } from "./ReviewList";
import { buildReview, buildSnapshot } from "~/test-utils";

let mockSnapshot = buildSnapshot();
const mockMutate = vi.fn();

vi.mock("~/client", async () => {
  const actual = await vi.importActual("~/client");
  return {
    ...(actual as Record<string, unknown>),
    useSuspenseSnapshot: () => ({ data: mockSnapshot }),
    useSendControl: () => ({ mutate: mockMutate, isPending: false }),
    useReviewDiff: () => ({ data: { diff: "", stat: "" }, isLoading: false, error: undefined }),
  };
});

describe("ReviewList", () => {
  beforeEach(() => {
    mockMutate.mockReset();
    mockSnapshot = buildSnapshot();
  });

  it("keeps a valid selection when reviews shrink", () => {
    const first = buildReview({ order_id: "o-1", title: "First" });
    const second = buildReview({ order_id: "o-2", title: "Second" });
    mockSnapshot = buildSnapshot({
      pending_reviews: [first, second],
      pending_review_count: 2,
    });

    const view = render(<ReviewList />);
    fireEvent.click(screen.getByRole("tab", { name: "Second" }));

    mockSnapshot = buildSnapshot({
      pending_reviews: [first],
      pending_review_count: 1,
    });
    view.rerender(<ReviewList />);

    expect(screen.getByText("Review Actions")).toBeInTheDocument();
    expect(screen.getByText(/Quality Review:/)).toBeInTheDocument();
    expect(screen.getByText("o-1")).toBeInTheDocument();
  });

  it("renders long review reason outside the fixed-height header", () => {
    const reason = "Rejected: 1. spec citation mismatch. 2. owner record missing.";
    mockSnapshot = buildSnapshot({
      pending_reviews: [buildReview({ order_id: "JOI-11", session_id: "sess-11", reason })],
      pending_review_count: 1,
    });

    const { container } = render(<ReviewList />);
    const header = container.querySelector("header.feed-header");
    const banner = container.querySelector(".review-reason-banner");
    expect(header?.textContent).not.toContain(reason);
    expect(banner?.textContent).toContain(reason);
  });

  it("renders PR-backed reviews with GitHub link and PR action labels", () => {
    mockSnapshot = buildSnapshot({
      mode: "supervised",
      landing: "pr",
      pending_reviews: [
        buildReview({
          order_id: "JOI-13",
          review_kind: "pr",
          pr_url: "https://github.com/JoinedAI/app/pull/5",
          pr_number: 5,
          pr_branch: "noodle/joi-13",
          worktree_name: "",
          worktree_path: "",
          reason: "Accepted: cargo xtask verify passed.",
        }),
      ],
      pending_review_count: 1,
    });

    render(<ReviewList />);
    expect(screen.getByText(/PR Review:/)).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: /PR #5/ })[0]).toHaveAttribute(
      "href",
      "https://github.com/JoinedAI/app/pull/5",
    );
    expect(screen.getByText("noodle/joi-13")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Merge PR" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Close PR & Dismiss" })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Merge PR" }));
    expect(mockMutate).toHaveBeenCalledWith(
      { action: "merge", order_id: "JOI-13" },
      expect.any(Object),
    );
  });

  it("labels worktree overrides clearly in PR landing mode", () => {
    mockSnapshot = buildSnapshot({
      mode: "supervised",
      landing: "pr",
      pending_reviews: [
        buildReview({
          order_id: "JOI-11",
          worktree_name: "joi-11-0-execute",
          reason: "blocked by stage message: Rejected",
        }),
      ],
      pending_review_count: 1,
    });

    render(<ReviewList />);
    expect(screen.getByRole("button", { name: "Override & Open PR" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Dismiss Order" })).toBeInTheDocument();
  });
});
