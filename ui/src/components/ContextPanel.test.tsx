import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { ContextPanel } from "./ContextPanel";
import { buildOrder, buildSession, buildSnapshot, buildStage } from "../test-utils";

const mockNavigate = vi.fn();
let mockSnapshot = buildSnapshot();
let mockActiveChannel: { type: "scheduler" } | { type: "agent"; sessionId: string } = {
  type: "scheduler",
};

vi.mock("@tanstack/react-router", () => ({
  useNavigate: () => mockNavigate,
}));

vi.mock("~/client", async () => {
  const actual = await vi.importActual("~/client");
  return {
    ...(actual as Record<string, unknown>),
    useSuspenseSnapshot: () => ({ data: mockSnapshot }),
    useActiveChannel: () => ({
      activeChannel: mockActiveChannel,
      setActiveChannel: vi.fn(),
    }),
    useReviewDiff: () => ({ data: undefined, isLoading: false, error: undefined }),
  };
});

describe("ContextPanel", () => {
  beforeEach(() => {
    mockNavigate.mockClear();
    const session = buildSession({ id: "actor-1", worktree_name: "wt-actor-1" });
    mockSnapshot = buildSnapshot({ sessions: [session] });
    mockActiveChannel = { type: "agent", sessionId: session.id };
  });

  it("renders the session worktree in the agent stats area", () => {
    render(<ContextPanel />);

    expect(screen.getByText("Worktree")).toBeInTheDocument();
    expect(screen.getByText("wt-actor-1")).toBeInTheDocument();
  });

  it("navigates when clicking active agents in scheduler context", async () => {
    mockActiveChannel = { type: "scheduler" };
    mockSnapshot = buildSnapshot({
      active: [
        buildSession({
          id: "joi-2-exec",
          display_name: "robust-turnip",
          task_key: "execute",
          status: "running",
        }),
        buildSession({
          id: "schedule-1",
          display_name: "",
          task_key: "schedule",
          status: "running",
        }),
      ],
    });

    render(<ContextPanel />);
    const user = userEvent.setup();

    await user.click(screen.getByRole("button", { name: "robust-turnip" }));
    expect(mockNavigate).toHaveBeenCalledWith({
      to: "/actor/$id",
      params: { id: "joi-2-exec" },
    });

    await user.click(screen.getByRole("button", { name: "schedule-1" }));
    expect(mockNavigate).toHaveBeenCalledWith({ to: "/" });
  });

  it("highlights running stages in StageRail and navigates on click", async () => {
    const session = buildSession({
      id: "joi-2-exec",
      display_name: "robust-turnip",
      task_key: "execute",
      status: "running",
    });
    mockActiveChannel = { type: "agent", sessionId: session.id };
    mockSnapshot = buildSnapshot({
      sessions: [session],
      orders: [
        buildOrder({
          id: "JOI-2",
          status: "active",
          stages: [
            buildStage({ status: "running", task_key: "execute", session_id: "joi-2-exec" }),
            buildStage({ status: "pending", task_key: "quality" }),
          ],
        }),
      ],
    });

    render(<ContextPanel />);
    const user = userEvent.setup();

    const executeBtn = screen.getByRole("button", { name: "execute" });
    expect(executeBtn.className).toContain("current");
    expect(executeBtn).not.toBeDisabled();

    const qualityBtn = screen.getByRole("button", { name: "quality" });
    expect(qualityBtn).toBeDisabled();

    await user.click(executeBtn);
    expect(mockNavigate).toHaveBeenCalledWith({
      to: "/actor/$id",
      params: { id: "joi-2-exec" },
    });
  });
});
