import { useNavigate } from "@tanstack/react-router";
import type { Stage, StageStatus } from "~/client";

const dotClass: Record<StageStatus, string> = {
  completed: "done",
  active: "active",
  running: "active",
  dispatching: "active",
  merging: "active",
  review: "active",
  pending: "pending",
  failed: "failed",
  skipped: "done",
  cancelled: "pending",
};

function isActiveStage(status: StageStatus): boolean {
  return (
    status === "active" ||
    status === "running" ||
    status === "dispatching" ||
    status === "merging" ||
    status === "review"
  );
}

export function StageRail({ stages }: { stages: Stage[] }) {
  const navigate = useNavigate();

  if (stages.length === 0) {
    return null;
  }

  return (
    <div className="stage-rail">
      {stages.map((stage, i) => {
        const isActive = isActiveStage(stage.status);
        const sessionId = stage.session_id;
        const stageKey =
          sessionId ||
          stage.task_key ||
          `${stage.skill || "stage"}:${stage.provider}:${stage.model}:${stage.group ?? "none"}`;
        return (
          <button
            type="button"
            key={stageKey}
            className={`stage-item ${isActive ? "current" : ""}`}
            disabled={!sessionId}
            onClick={() => {
              if (sessionId) {
                navigate({ to: "/actor/$id", params: { id: sessionId } });
              }
            }}
            style={{
              animation: "fade-in 0.15s ease-out both",
              animationDelay: `${i * 30}ms`,
            }}
          >
            <div className={`stage-dot ${dotClass[stage.status] || "pending"}`} />
            <span>{stage.task_key || stage.skill || `Stage ${i + 1}`}</span>
          </button>
        );
      })}
    </div>
  );
}
