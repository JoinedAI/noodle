#!/usr/bin/env bash
set -euo pipefail

# Manage a persistent macOS launchd Noodle daemon + Tailscale HTTPS Serve proxy.
# Designed to be run from the Noodle fork repo (or via ~/.local/bin/noodle-service).

SCRIPT_PATH="${BASH_SOURCE[0]}"
while [[ -L "$SCRIPT_PATH" ]]; do
  LINK_DIR="$(cd -P "$(dirname "$SCRIPT_PATH")" && pwd)"
  SCRIPT_PATH="$(readlink "$SCRIPT_PATH")"
  [[ "$SCRIPT_PATH" != /* ]] && SCRIPT_PATH="$LINK_DIR/$SCRIPT_PATH"
done
NOODLE_REPO="$(cd -P "$(dirname "$SCRIPT_PATH")/.." && pwd)"

LABEL="${NOODLE_SERVICE_LABEL:-ai.joined.noodle}"
UID_NUM="$(id -u)"
DOMAIN_TARGET="gui/${UID_NUM}/${LABEL}"
PLIST_PATH="${NOODLE_SERVICE_PLIST:-$HOME/Library/LaunchAgents/${LABEL}.plist}"

default_project_dir() {
  if [[ -n "${NOODLE_PROJECT_DIR:-}" ]]; then
    printf '%s\n' "$NOODLE_PROJECT_DIR"
    return
  fi
  if [[ -f "$PWD/.noodle.toml" && "$PWD" != "$NOODLE_REPO" ]]; then
    printf '%s\n' "$PWD"
    return
  fi
  if [[ -f "$(dirname "$NOODLE_REPO")/joinedv2/.noodle.toml" ]]; then
    printf '%s\n' "$(dirname "$NOODLE_REPO")/joinedv2"
    return
  fi
  printf '%s\n' "$PWD"
}

PROJECT_DIR="$(default_project_dir)"
NOODLE_BIN="${NOODLE_BIN:-$HOME/.local/bin/noodle}"

read_configured_port() {
  local toml="$PROJECT_DIR/.noodle.toml"
  if [[ -f "$toml" ]]; then
    local p
    p="$(awk '
      /^\[server\][[:space:]]*$/ { in_server=1; next }
      /^\[/ { in_server=0 }
      in_server && /^[[:space:]]*port[[:space:]]*=/ {
        gsub(/[^0-9]/, "", $2)
        if ($2 != "") { print $2; exit }
      }
    ' "$toml")"
    if [[ -n "$p" ]]; then
      printf '%s\n' "$p"
      return
    fi
  fi
  printf '3333\n'
}

PORT="${NOODLE_PORT:-$(read_configured_port)}"
LOCK_FILE="$PROJECT_DIR/.noodle/noodle.lock"
OUT_LOG="$PROJECT_DIR/.noodle/daemon.out.log"
ERR_LOG="$PROJECT_DIR/.noodle/daemon.err.log"

usage() {
  cat <<EOF
Usage: $(basename "$0") <command> [options]

Commands:
  status                    Show launchd state, live port, active cooks, and Tailscale URL
  install [--tailscale]     Write/update $PLIST_PATH (does not restart Noodle)
  build [--ui]              Atomically rebuild bin/noodle (safe while Noodle is running)
  drain [--wait]            Tell live Noodle to finish active cooks without starting new ones
  start [--force]           Bootstrap and start the persistent launchd service on :$PORT
  restart [--drain|--force] Safely restart (or cut over from manual :3000) into launchd on :$PORT
  deploy [--ui] [--drain|--force]
                            Rebuild bin/noodle and restart safely
  stop                      Stop and unload the launchd service (or manual lock PID)
  logs [-f]                 Show or follow daemon logs ($ERR_LOG)
  tailscale                 Configure portless Tailscale HTTPS proxy / -> 127.0.0.1:$PORT

Options / Env:
  --project <dir>           Target repo (default: $PROJECT_DIR)
  --port <port>             Pinned port (default from .noodle.toml: $PORT)
  --label <label>           launchd label (default: $LABEL)
EOF
}

die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

lock_pid() {
  if [[ -f "$LOCK_FILE" ]]; then
    local pid
    pid="$(tr -dc '0-9' < "$LOCK_FILE" || true)"
    if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
      printf '%s\n' "$pid"
      return 0
    fi
  fi
  return 1
}

launchd_loaded() {
  launchctl print "$DOMAIN_TARGET" >/dev/null 2>&1
}

launchd_pid() {
  launchctl print "$DOMAIN_TARGET" 2>/dev/null | awk '/pid = / { print $3; exit }'
}

detect_live_port() {
  local p
  for p in "$PORT" 3000; do
    if curl -fsS --max-time 2 "http://127.0.0.1:${p}/api/snapshot" >/dev/null 2>&1; then
      printf '%s\n' "$p"
      return 0
    fi
  done
  return 1
}

fetch_snapshot() {
  local p="$1"
  curl -fsS --max-time 3 "http://127.0.0.1:${p}/api/snapshot" 2>/dev/null
}

active_work_cooks_from_snapshot() {
  python3 -c '
import json, sys
snap = json.load(sys.stdin)
cooks = [
    s for s in (snap.get("sessions") or [])
    if s.get("status") == "running" and (s.get("task_key") or "").lower() != "schedule"
]
for c in cooks:
    sid = c.get("id") or "?"
    tk = c.get("task_key") or "?"
    prov = c.get("provider") or "?"
    print(f"{sid} ({tk} / {prov})")
'
}

active_work_cook_count() {
  local p="$1"
  local snap
  snap="$(fetch_snapshot "$p")" || { printf '0\n'; return; }
  local lines
  lines="$(printf '%s' "$snap" | active_work_cooks_from_snapshot)"
  if [[ -z "$lines" ]]; then
    printf '0\n'
  else
    printf '%s\n' "$lines" | wc -l | tr -d ' '
  fi
}

tailscale_url() {
  if ! command -v tailscale >/dev/null 2>&1; then
    return
  fi
  tailscale serve status 2>/dev/null | awk '
    /^https:\/\/[^ ]+ \(tailnet only\)$/ { url=$1; next }
    url != "" && /^\|-- \/ proxy / { print url " -> " $4; url="" }
  ' | head -n 1
}

cmd_status() {
  local lpid=""
  if launchd_loaded; then
    lpid="$(launchd_pid || true)"
    printf 'launchd:   loaded (%s, pid=%s)\n' "$LABEL" "${lpid:-none}"
  else
    printf 'launchd:   not loaded (%s)\n' "$LABEL"
  fi

  local pid=""
  if pid="$(lock_pid)"; then
    printf 'lockfile:  pid=%s (%s)\n' "$pid" "$(ps -p "$pid" -o etime=,command= 2>/dev/null | xargs || true)"
  else
    printf 'lockfile:  none\n'
  fi

  local live_port=""
  if live_port="$(detect_live_port)"; then
    local snap loop_state mode landing reviews
    snap="$(fetch_snapshot "$live_port")"
    loop_state="$(printf '%s' "$snap" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("loop_state","?"))')"
    mode="$(printf '%s' "$snap" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("mode","?"))')"
    landing="$(printf '%s' "$snap" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(d.get("landing","local"))')"
    reviews="$(printf '%s' "$snap" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(len(d.get("pending_reviews") or []))')"
    printf 'http:      http://127.0.0.1:%s (state=%s mode=%s/%s reviews=%s)\n' "$live_port" "$loop_state" "$mode" "$landing" "$reviews"
    if [[ "$live_port" != "$PORT" ]]; then
      printf 'note:      running on legacy port %s; .noodle.toml pins port %s\n' "$live_port" "$PORT"
    fi
    local cooks
    cooks="$(printf '%s' "$snap" | active_work_cooks_from_snapshot)"
    if [[ -n "$cooks" ]]; then
      printf 'cooks:     running:\n'
      while IFS= read -r line; do
        printf '           - %s\n' "$line"
      done <<< "$cooks"
    else
      printf 'cooks:     0 active work cooks (safe to restart)\n'
    fi
  else
    printf 'http:      not reachable on :%s or :3000\n' "$PORT"
  fi

  local ts
  ts="$(tailscale_url || true)"
  if [[ -n "$ts" ]]; then
    printf 'tailscale: %s\n' "$ts"
  fi
}

cmd_tailscale() {
  command -v tailscale >/dev/null 2>&1 || die "tailscale CLI not found"
  tailscale serve --bg --https=443 --set-path=/ "http://127.0.0.1:${PORT}"
  tailscale serve status
}

cmd_install() {
  local setup_ts=0
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --tailscale) setup_ts=1 ;;
      *) die "unknown install option: $1" ;;
    esac
    shift
  done

  mkdir -p "$(dirname "$PLIST_PATH")" "$PROJECT_DIR/.noodle"
  local env_path="$HOME/.local/bin:$HOME/.cargo/bin:/opt/homebrew/bin:/opt/homebrew/sbin:$HOME/.gemini/antigravity-cli/bin:$HOME/Library/pnpm/bin:$HOME/.antigravity/antigravity/bin:$HOME/go/bin:$HOME/.bun/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
  if [[ -d "$HOME/.nvm/versions/node" ]]; then
    local latest_node
    latest_node="$(ls -1d "$HOME/.nvm/versions/node"/*/bin 2>/dev/null | sort -V | tail -n 1 || true)"
    if [[ -n "$latest_node" ]]; then
      env_path="$env_path:$latest_node"
    fi
  fi

  cat > "$PLIST_PATH" <<EOF
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>${LABEL}</string>

    <key>ProgramArguments</key>
    <array>
        <string>${NOODLE_BIN}</string>
        <string>start</string>
    </array>

    <key>WorkingDirectory</key>
    <string>${PROJECT_DIR}</string>

    <key>EnvironmentVariables</key>
    <dict>
        <key>HOME</key>
        <string>${HOME}</string>
        <key>NOODLE_NO_BROWSER</key>
        <string>1</string>
        <key>PATH</key>
        <string>${env_path}</string>
    </dict>

    <key>LimitLoadToSessionType</key>
    <array>
        <string>Aqua</string>
        <string>Background</string>
    </array>

    <key>RunAtLoad</key>
    <true/>

    <key>KeepAlive</key>
    <dict>
        <key>SuccessfulExit</key>
        <false/>
    </dict>

    <key>ThrottleInterval</key>
    <integer>15</integer>

    <key>ExitTimeOut</key>
    <integer>30</integer>

    <key>SoftResourceLimits</key>
    <dict>
        <key>NumberOfFiles</key>
        <integer>4096</integer>
    </dict>

    <key>StandardOutPath</key>
    <string>${OUT_LOG}</string>

    <key>StandardErrorPath</key>
    <string>${ERR_LOG}</string>
</dict>
</plist>
EOF

  plutil -lint "$PLIST_PATH"
  printf 'Installed LaunchAgent: %s (not started yet)\n' "$PLIST_PATH"

  if [[ "$setup_ts" -eq 1 ]]; then
    cmd_tailscale
  fi
}

cmd_build() {
  local build_ui=0
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --ui) build_ui=1 ;;
      *) die "unknown build option: $1" ;;
    esac
    shift
  done

  if [[ "$build_ui" -eq 1 ]]; then
    printf 'Building noodle-ui...\n'
    (cd "$NOODLE_REPO" && pnpm --filter noodle-ui build)
  fi
  printf 'Atomically building %s/bin/noodle...\n' "$NOODLE_REPO"
  (cd "$NOODLE_REPO" && go build -o ./bin/noodle.new . && mv -f ./bin/noodle.new ./bin/noodle)
  ls -la "$NOODLE_REPO/bin/noodle"
}

cmd_drain() {
  local wait_done=0
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --wait) wait_done=1 ;;
      *) die "unknown drain option: $1" ;;
    esac
    shift
  done

  local live_port
  live_port="$(detect_live_port)" || die "no running Noodle HTTP server on :$PORT or :3000"
  printf 'Sending drain to http://127.0.0.1:%s...\n' "$live_port"
  curl -fsS -X POST "http://127.0.0.1:${live_port}/api/control" \
    -H 'Content-Type: application/json' \
    -d '{"action":"drain"}'
  printf '\n'

  if [[ "$wait_done" -eq 1 ]]; then
    printf 'Waiting for active work cooks to finish...\n'
    while true; do
      if ! curl -fsS --max-time 2 "http://127.0.0.1:${live_port}/api/snapshot" >/dev/null 2>&1; then
        printf 'Noodle exited cleanly after drain.\n'
        return 0
      fi
      local count
      count="$(active_work_cook_count "$live_port")"
      if [[ "$count" -eq 0 ]]; then
        printf 'All active work cooks finished.\n'
        return 0
      fi
      printf '  %s active cook(s) still running...\n' "$count"
      sleep 10
    done
  fi
}

stop_non_launchd_pid() {
  local pid=""
  if pid="$(lock_pid)"; then
    local lpid=""
    if launchd_loaded; then
      lpid="$(launchd_pid || true)"
    fi
    if [[ -n "$lpid" && "$pid" == "$lpid" ]]; then
      return 0
    fi
    printf 'Stopping existing non-launchd Noodle process (pid=%s)...\n' "$pid"
    kill -TERM "$pid" 2>/dev/null || true
    local i
    for i in $(seq 1 20); do
      if ! kill -0 "$pid" 2>/dev/null; then
        return 0
      fi
      sleep 1
    done
    die "process $pid did not exit within 20s"
  fi
}

wait_for_port() {
  local i
  for i in $(seq 1 30); do
    if curl -fsS --max-time 2 "http://127.0.0.1:${PORT}/api/snapshot" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.5
  done
  die "Noodle did not come up on http://127.0.0.1:${PORT} within 15s (check $ERR_LOG)"
}

ensure_safe_to_interrupt() {
  local mode="$1" # safe | drain | force
  local live_port=""
  live_port="$(detect_live_port || true)"
  if [[ -z "$live_port" ]]; then
    return 0
  fi
  local count
  count="$(active_work_cook_count "$live_port")"
  if [[ "$count" -eq 0 ]]; then
    return 0
  fi
  case "$mode" in
    force)
      printf 'Warning: interrupting %s active cook(s) (--force); dirty worktrees will resume on restart.\n' "$count"
      ;;
    drain)
      cmd_drain --wait
      ;;
    *)
      printf 'Refusing to restart: %s active cook(s) still running on :%s:\n' "$count" "$live_port" >&2
      fetch_snapshot "$live_port" | active_work_cooks_from_snapshot | sed 's/^/  - /' >&2
      printf 'Re-run with --drain (wait for them to finish) or --force (interrupt now).\n' >&2
      exit 2
      ;;
  esac
}

cmd_start() {
  local mode="safe"
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --force) mode="force" ;;
      --drain) mode="drain" ;;
      *) die "unknown start option: $1" ;;
    esac
    shift
  done

  [[ -f "$PLIST_PATH" ]] || cmd_install
  if launchd_loaded && [[ -n "$(launchd_pid || true)" ]]; then
    printf 'Service %s is already running (pid=%s).\n' "$LABEL" "$(launchd_pid)"
    cmd_status
    return 0
  fi

  ensure_safe_to_interrupt "$mode"
  stop_non_launchd_pid

  if launchd_loaded; then
    launchctl kickstart -k "$DOMAIN_TARGET"
  else
    launchctl bootstrap "gui/${UID_NUM}" "$PLIST_PATH"
  fi
  wait_for_port
  printf 'Noodle is running persistently under launchd on http://127.0.0.1:%s\n' "$PORT"
  cmd_status
}

cmd_restart() {
  local mode="safe"
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --drain) mode="drain" ;;
      --force) mode="force" ;;
      *) die "unknown restart option: $1" ;;
    esac
    shift
  done

  [[ -f "$PLIST_PATH" ]] || cmd_install
  ensure_safe_to_interrupt "$mode"
  stop_non_launchd_pid

  if launchd_loaded; then
    launchctl kickstart -k "$DOMAIN_TARGET"
  else
    launchctl bootstrap "gui/${UID_NUM}" "$PLIST_PATH"
  fi
  wait_for_port
  printf 'Noodle restarted persistently under launchd on http://127.0.0.1:%s\n' "$PORT"
  cmd_status
}

cmd_deploy() {
  local build_args=()
  local restart_args=()
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --ui) build_args+=(--ui) ;;
      --drain|--force) restart_args+=("$1") ;;
      *) die "unknown deploy option: $1" ;;
    esac
    shift
  done

  cmd_build "${build_args[@]}"
  cmd_restart "${restart_args[@]}"
}

cmd_stop() {
  if launchd_loaded; then
    launchctl bootout "$DOMAIN_TARGET"
    printf 'Stopped and unloaded launchd service %s.\n' "$LABEL"
  else
    stop_non_launchd_pid
    printf 'Stopped Noodle.\n'
  fi
}

cmd_logs() {
  local follow=0
  while [[ $# -gt 0 ]]; do
    case "$1" in
      -f|--follow) follow=1 ;;
      *) die "unknown logs option: $1" ;;
    esac
    shift
  done

  touch "$ERR_LOG" "$OUT_LOG"
  if [[ "$follow" -eq 1 ]]; then
    tail -n 50 -f "$ERR_LOG" "$OUT_LOG"
  else
    tail -n 50 "$ERR_LOG"
  fi
}

# Parse global options before subcommand.
while [[ $# -gt 0 ]]; do
  case "$1" in
    --project) PROJECT_DIR="$2"; PORT="$(read_configured_port)"; LOCK_FILE="$PROJECT_DIR/.noodle/noodle.lock"; OUT_LOG="$PROJECT_DIR/.noodle/daemon.out.log"; ERR_LOG="$PROJECT_DIR/.noodle/daemon.err.log"; shift 2 ;;
    --port) PORT="$2"; shift 2 ;;
    --label) LABEL="$2"; DOMAIN_TARGET="gui/${UID_NUM}/${LABEL}"; PLIST_PATH="$HOME/Library/LaunchAgents/${LABEL}.plist"; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) break ;;
  esac
done

CMD="${1:-}"
shift || true

case "$CMD" in
  status) cmd_status "$@" ;;
  install) cmd_install "$@" ;;
  build) cmd_build "$@" ;;
  drain) cmd_drain "$@" ;;
  start) cmd_start "$@" ;;
  restart) cmd_restart "$@" ;;
  deploy) cmd_deploy "$@" ;;
  stop) cmd_stop "$@" ;;
  logs) cmd_logs "$@" ;;
  tailscale) cmd_tailscale "$@" ;;
  ""|-h|--help|help) usage ;;
  *) die "unknown command: $CMD (run with --help)" ;;
esac
