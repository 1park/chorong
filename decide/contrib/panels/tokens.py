"""Write Claude or Codex token usage panels from quotapace and local logs."""

from __future__ import annotations

import argparse
import datetime as dt
import json
import math
import os
import pathlib
import re
import subprocess
import sys
from collections.abc import Mapping, Sequence
from typing import Any

# Support system /usr/bin/python3 (<3.11) when invoked from cron.
_UTC = dt.timezone.utc  # noqa: UP017

_DURATION_RE = re.compile(
    r"^\s*(?:(\d+)d)?(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?\s*$"
)
_DEFAULT_INTERVAL = "30m"
_DEFAULT_UNIT = "tokens"
_DEFAULT_PANEL_ID = "tokens"
_DEFAULT_TITLE = "Tokens"
_DEFAULT_SOURCE = "tokens.sh"
_CODEX_PANEL_ID = "codex-tokens"
_CODEX_QUOTA_SOURCES = ("codex-session", "plugin:codex")
# Match the quotapace status default.
_CODEX_QUOTA_FRESHNESS = dt.timedelta(hours=6)
_CODEX_TIMESTAMP = re.compile(
    r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)"
)


def resolve_limit(raw: str | None, environ: Mapping[str, str]) -> float:
    """Resolve and validate the required monthly token limit."""
    value = raw if raw is not None else environ.get("DECIDE_TOKENS_LIMIT", "")
    text = value.strip()
    if not text:
        raise ValueError(
            "--limit or DECIDE_TOKENS_LIMIT must be set (no plan default)"
        )
    try:
        num = float(text)
    except ValueError as err:
        raise ValueError(f"limit {text!r} must be a number") from err
    if not math.isfinite(num):
        raise ValueError(f"limit {text!r} must be finite")
    if num <= 0:
        raise ValueError(f"limit {text!r} must be positive")
    return num


def parse_duration_seconds(raw: str) -> int:
    """Parse a positive duration like '30m', '1h30m', or '1d' into seconds."""
    match = _DURATION_RE.match(raw)
    if not match or not any(match.groups()):
        raise ValueError(f"invalid duration {raw!r}")
    days, hours, mins, secs = (int(g or 0) for g in match.groups())
    total = days * 86400 + hours * 3600 + mins * 60 + secs
    if total <= 0:
        raise ValueError(f"duration {raw!r} must be positive")
    return total


def format_duration(seconds: int) -> str:
    """Format positive seconds as a concise Go duration string."""
    if seconds <= 0:
        raise ValueError(f"duration seconds {seconds} must be positive")
    hours, rem = divmod(seconds, 3600)
    mins, secs = divmod(rem, 60)
    parts: list[str] = []
    if hours:
        parts.append(f"{hours}h")
    if mins:
        parts.append(f"{mins}m")
    if secs:
        parts.append(f"{secs}s")
    return "".join(parts)


def double_duration(raw: str) -> str:
    """Return twice the given duration formatted for decide --stale-after."""
    return format_duration(parse_duration_seconds(raw) * 2)


def parse_rfc3339(text: str) -> dt.datetime | None:
    """Parse an RFC 3339 timestamp string into a UTC-aware datetime."""
    cleaned = text.strip()
    if not cleaned:
        return None
    if cleaned.endswith("Z"):
        cleaned = cleaned[:-1] + "+00:00"
    try:
        parsed = dt.datetime.fromisoformat(cleaned)
    except ValueError:
        return None
    if parsed.tzinfo is None:
        return parsed.replace(tzinfo=_UTC)
    return parsed.astimezone(_UTC)


def format_rfc3339(when: dt.datetime) -> str:
    """Format a datetime as UTC RFC 3339 with Z suffix."""
    return when.astimezone(_UTC).strftime("%Y-%m-%dT%H:%M:%SZ")


def fetch_claude_usage(binary: str) -> dict[str, Any] | None:
    """Run ``quotapace collect claude --json`` and return parsed JSON if available."""
    try:
        proc = subprocess.run(
            [binary, "collect", "claude", "--json"],
            check=False,
            capture_output=True,
            text=True,
            timeout=15,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    if proc.returncode != 0 or not proc.stdout.strip():
        return None
    try:
        data = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return None
    return data if isinstance(data, dict) else None


def fetch_quotapace_status(
    binary: str,
    profile: str = "",
) -> dict[str, Any] | None:
    """Run ``quotapace status --json`` and return parsed snapshot JSON."""
    cmd = [binary, "status", "--json"]
    if profile:
        cmd.extend(["--profile", profile])
    try:
        proc = subprocess.run(
            cmd,
            check=False,
            capture_output=True,
            text=True,
            timeout=15,
        )
    except (OSError, subprocess.SubprocessError):
        return None
    # quotapace status exits 0=green, 1=amber, 2=red, 3=missing/stale.
    if proc.returncode not in (0, 1, 2, 3) or not proc.stdout.strip():
        return None
    try:
        data = json.loads(proc.stdout)
    except json.JSONDecodeError:
        return None
    return data if isinstance(data, dict) else None


def _select_quotapace_window(
    windows: Sequence[dict[str, Any]],
    preferred: str,
) -> dict[str, Any] | None:
    if preferred:
        for win in windows:
            if win.get("window") == preferred:
                return win
        return None
    for candidate in ("30d", "monthly", "7d"):
        for win in windows:
            proj = win.get("projection")
            if (
                win.get("window") == candidate
                and isinstance(proj, dict)
                and proj.get("hoursTo100") is not None
            ):
                return win
    for win in windows:
        proj = win.get("projection")
        if isinstance(proj, dict) and proj.get("hoursTo100") is not None:
            return win
    return None


def _codex_quota_reading(win: Mapping[str, Any]) -> bool:
    latest = win.get("latest")
    return (
        isinstance(latest, dict)
        and latest.get("source") in _CODEX_QUOTA_SOURCES
    )


def quotapace_crossing_at(
    status: Mapping[str, Any] | None,
    window: str = "",
    now: dt.datetime | None = None,
) -> dt.datetime | None:
    """Compute the projected crossing timestamp from quotapace status JSON."""
    if not status:
        return None
    profiles = status.get("profiles")
    if not isinstance(profiles, list):
        return None
    snap_now = (
        parse_rfc3339(str(status.get("now", "")))
        or now
        or dt.datetime.now(_UTC)
    )
    for prof in profiles:
        if not isinstance(prof, dict):
            continue
        windows = prof.get("windows")
        if not isinstance(windows, list):
            continue
        selected = _select_quotapace_window(
            [
                w
                for w in windows
                if isinstance(w, dict) and not _codex_quota_reading(w)
            ],
            window,
        )
        if not selected:
            continue
        proj = selected.get("projection")
        if not isinstance(proj, dict):
            continue
        hours = proj.get("hoursTo100")
        if not isinstance(hours, (int, float)) or not math.isfinite(hours):
            continue
        anchor = parse_rfc3339(str(proj.get("at", ""))) or snap_now
        return anchor + dt.timedelta(hours=float(hours))
    return None


def _extract_usage_tokens(usage: Any) -> int:
    if not isinstance(usage, dict):
        return 0
    fields = (
        "input_tokens",
        "output_tokens",
        "cache_creation_input_tokens",
        "cache_read_input_tokens",
    )
    total = 0
    for key in fields:
        val = usage.get(key, 0)
        if isinstance(val, (int, float)) and val > 0:
            total += int(val)
    return total


def _event_date(event: Mapping[str, Any], fallback: dt.date) -> dt.date:
    raw_ts = event.get("timestamp")
    if isinstance(raw_ts, str):
        parsed = parse_rfc3339(raw_ts)
        if parsed is not None:
            return parsed.date()
    return fallback


def _read_session_file(
    path: pathlib.Path,
) -> list[tuple[dt.date, int]]:
    try:
        mtime = dt.datetime.fromtimestamp(path.stat().st_mtime, tz=_UTC)
    except OSError:
        return []
    fallback_date = mtime.date()
    seen_msgs: dict[str, tuple[dt.date, int]] = {}
    unnamed: list[tuple[dt.date, int]] = []
    result_fallback: tuple[dt.date, int] | None = None

    try:
        text = path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return []

    for raw_line in text.splitlines():
        line = raw_line.strip()
        if not line:
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(event, dict):
            continue
        ev_type = event.get("type")
        ev_date = _event_date(event, fallback_date)
        if ev_type == "assistant":
            msg = event.get("message")
            if not isinstance(msg, dict):
                continue
            tokens = _extract_usage_tokens(msg.get("usage"))
            msg_id = msg.get("id")
            if isinstance(msg_id, str) and msg_id:
                prev = seen_msgs.get(msg_id)
                if prev is None or tokens >= prev[1]:
                    seen_msgs[msg_id] = (ev_date, tokens)
            elif tokens > 0:
                unnamed.append((ev_date, tokens))
        elif ev_type == "result":
            tokens = _extract_usage_tokens(event.get("usage"))
            if tokens > 0:
                result_fallback = (ev_date, tokens)

    records = [*seen_msgs.values(), *unnamed]
    if records:
        return records
    return [result_fallback] if result_fallback is not None else []


def default_logs_dir(environ: Mapping[str, str]) -> pathlib.Path:
    """Return the Claude Code projects directory from env or HOME."""
    cfg_dir = environ.get("CLAUDE_CONFIG_DIR", "").strip()
    if cfg_dir:
        return pathlib.Path(cfg_dir) / "projects"
    home = environ.get("HOME", "").strip()
    if home:
        return pathlib.Path(home) / ".claude" / "projects"
    return pathlib.Path(".claude") / "projects"


def read_daily_tokens(
    projects_dir: pathlib.Path,
    year: int,
    month: int,
    today: dt.date,
) -> dict[dt.date, int]:
    """Aggregate local Claude Code JSONL token usage by day for the month."""
    if not projects_dir.is_dir():
        return {}
    daily: dict[dt.date, int] = {}
    for path in sorted(projects_dir.rglob("*.jsonl")):
        if not path.is_file():
            continue
        for ev_date, tokens in _read_session_file(path):
            if (
                ev_date.year == year
                and ev_date.month == month
                and ev_date <= today
                and tokens > 0
            ):
                daily[ev_date] = daily.get(ev_date, 0) + tokens
    return daily


def _codex_total(usage: Any) -> int | None:
    total = usage.get("total_tokens") if isinstance(usage, dict) else None
    return total if type(total) is int and total >= 0 else None


def _codex_event_time(value: Any) -> dt.datetime | None:
    match = (
        _CODEX_TIMESTAMP.fullmatch(value) if isinstance(value, str) else None
    )
    if match is None:
        return None
    seconds, fraction, offset = match.groups()
    # Python 3.9 only parses fractional precision of three or six digits.
    micros = (fraction or "")[:6].ljust(6, "0")
    return parse_rfc3339(f"{seconds}.{micros}{offset}")


def _read_codex_rollout(
    path: pathlib.Path,
    threads: dict[str, set[tuple[dt.datetime, int, int]]],
    forks: dict[str, tuple[dt.datetime, str]],
) -> None:
    events: set[tuple[dt.datetime, int, int]] | None = None
    try:
        with path.open(encoding="utf-8", errors="replace") as stream:
            for line in stream:
                if (
                    '"session_meta"' not in line
                    and '"token_count"' not in line
                ):
                    continue
                try:
                    item = json.loads(line)
                except ValueError:
                    continue
                if not isinstance(item, dict) or not isinstance(
                    item.get("payload"), dict
                ):
                    continue
                payload = item["payload"]
                at = _codex_event_time(item.get("timestamp"))
                if at is None:
                    continue
                if events is None and item.get("type") == "session_meta":
                    thread = payload.get("id")
                    if not isinstance(thread, str) or not thread:
                        return
                    events = threads.setdefault(thread, set())
                    parent = payload.get("forked_from_id")
                    history = payload.get("history_base")
                    if isinstance(history, dict):
                        parent = history.get("thread_id") or parent
                    if isinstance(parent, str) and parent:
                        fork = (at, parent)
                        forks[thread] = min(fork, forks.get(thread, fork))
                if (
                    events is None
                    or item.get("type") != "event_msg"
                    or payload.get("type") != "token_count"
                ):
                    continue
                info = payload.get("info")
                if not isinstance(info, dict):
                    continue
                total = _codex_total(info.get("total_token_usage"))
                if total is not None:
                    last = _codex_total(info.get("last_token_usage")) or 0
                    events.add((at, total, last))
    except OSError:
        return


def read_codex_daily_tokens(
    home: pathlib.Path, now: dt.datetime
) -> dict[dt.date, int]:
    """Aggregate supported local Codex token-count changes by UTC day."""
    month_start = now.date().replace(day=1)
    threads: dict[str, set[tuple[dt.datetime, int, int]]] = {}
    forks: dict[str, tuple[dt.datetime, str]] = {}
    for directory in ("sessions", "archived_sessions"):
        for path in (home / directory).rglob("rollout-*.jsonl"):
            _read_codex_rollout(path, threads, forks)

    daily: dict[dt.date, int] = {}
    for thread, events in threads.items():
        fork_at, parent = forks.get(thread, (None, ""))
        parent_events = threads.get(parent, set())
        previous_total = 0
        previous_day = None
        for event in sorted(events):
            at, total, last = event
            if at > now:
                break
            day = at.date()
            delta = total - previous_total
            tokens = 0
            if 0 < delta and previous_day == day:
                tokens = delta
            elif 0 < last <= delta and previous_day is not None:
                tokens = last
            elif total == last and delta != 0:
                tokens = total
            # Copied history establishes the child's baseline without adding usage.
            copied = (
                fork_at is not None and at < fork_at
            ) or event in parent_events
            if tokens and day >= month_start and not copied:
                daily[day] = daily.get(day, 0) + tokens
            previous_total, previous_day = total, day
    return daily


def build_codex_list(
    daily: Mapping[dt.date, int],
    status: Mapping[str, Any] | None,
    profile: str,
    now: dt.datetime,
) -> dict[str, Any]:
    """List account-quota readings separately from the local UTC daily counts."""
    quota: dict[str, str] = {}
    profiles = (status or {}).get("profiles")
    if isinstance(profiles, list):
        for entry in profiles:
            if not isinstance(entry, dict) or entry.get("profile") != profile:
                continue
            windows = entry.get("windows")
            if not isinstance(windows, list):
                continue
            for win in windows:
                if (
                    not isinstance(win, dict)
                    or win.get("window") not in ("5h", "7d")
                    or not _codex_quota_reading(win)
                ):
                    continue
                latest = win["latest"]
                observed = _codex_event_time(latest.get("at"))
                reset = _codex_event_time(latest.get("resetsAt"))
                percent = latest.get("percent")
                if (
                    observed is not None
                    and now - _CODEX_QUOTA_FRESHNESS <= observed <= now
                    and reset is not None
                    and now < reset
                    and type(percent) in (int, float)
                    and 0 <= percent <= 100
                ):
                    quota[win["window"]] = f"{percent:g}% used"

    rows = [
        {
            "label": f"Account quota · {window}",
            "value": quota.get(window, "No data"),
        }
        for window in ("5h", "7d")
    ]
    rows += [
        {
            "label": f"{day.isoformat()} UTC",
            "value": f"{daily[day]:,} local tokens",
        }
        for day in sorted(daily, reverse=True)
    ]
    if not daily:
        rows.append(
            {"label": "Local usage (UTC)", "value": "No data this month"}
        )
    return {"rows": rows}


def _linear_crossing_at(
    series: Sequence[dict[str, Any]],
    limit: float,
    now: dt.datetime,
) -> dt.datetime | None:
    if not series:
        return None
    total = float(series[-1]["v"])
    if total <= 0:
        return None
    if total >= limit:
        for point in series:
            if float(point["v"]) >= limit:
                crossed_day = dt.date.fromisoformat(str(point["t"]))
                if crossed_day == now.date():
                    return now
                return dt.datetime.combine(
                    crossed_day, dt.time(23, 59, 59), tzinfo=_UTC
                )
        return now
    first_day = dt.date.fromisoformat(str(series[0]["t"]))
    start = dt.datetime.combine(first_day, dt.time.min, tzinfo=_UTC)
    elapsed_hours = max((now - start).total_seconds() / 3600.0, 1.0)
    rate_per_hour = total / elapsed_hours
    if rate_per_hour <= 0:
        return None
    hours_left = (limit - total) / rate_per_hour
    return now + dt.timedelta(hours=hours_left)


def build_chart_data(
    daily_tokens: Mapping[dt.date, int],
    *,
    limit: float,
    unit: str,
    today: dt.date,
    now: dt.datetime,
    qp_crossing: dt.datetime | None = None,
) -> dict[str, Any]:
    """Build a decide Chart payload with cumulative daily series and forecast."""
    active_days = sorted(d for d, v in daily_tokens.items() if v > 0)
    series: list[dict[str, Any]] = []
    if active_days:
        cur = active_days[0]
        running = 0
        while cur <= today:
            running += daily_tokens.get(cur, 0)
            series.append({"t": cur.isoformat(), "v": running})
            cur += dt.timedelta(days=1)
    else:
        series.append({"t": today.isoformat(), "v": 0})

    crossing = qp_crossing or _linear_crossing_at(series, limit, now)
    data: dict[str, Any] = {
        "series": series,
        "unit": unit,
        "limit": limit,
    }
    if crossing is not None:
        data["projection"] = {
            "to": limit,
            "at": format_rfc3339(crossing),
        }
    return data


def build_title(
    explicit: str | None,
    claude_usage: Mapping[str, Any] | None,
) -> str:
    """Format the panel title, surfacing current window usage if available."""
    if explicit:
        return explicit
    if not claude_usage:
        return _DEFAULT_TITLE
    parts: list[str] = []
    if claude_usage.get("fiveHour") is not None:
        parts.append(f"5h {claude_usage['fiveHour']}%")
    if claude_usage.get("sevenDay") is not None:
        parts.append(f"7d {claude_usage['sevenDay']}%")
    if not parts:
        return _DEFAULT_TITLE
    return f"{_DEFAULT_TITLE} ({', '.join(parts)})"


def write_panel(
    *,
    decide_bin: str,
    remote: str,
    panel_id: str,
    title: str,
    data: Mapping[str, Any],
    stale_after: str,
    source: str,
    kind: str = "Chart",
) -> None:
    """Invoke ``decide panel set`` with panel data JSON on stdin."""
    cmd = [decide_bin]
    if remote:
        cmd.extend(["--remote", remote])
    cmd.extend(
        [
            "panel",
            "set",
            panel_id,
            "--title",
            title,
            "--kind",
            kind,
            "--file",
            "-",
            "--stale-after",
            stale_after,
            "--source",
            source,
        ]
    )
    subprocess.run(
        cmd,
        input=json.dumps(data) + "\n",
        text=True,
        check=True,
    )


def _build_parser(environ: Mapping[str, str]) -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        description="Write a Decide token usage panel for Claude or Codex."
    )
    parser.add_argument(
        "--provider", choices=("claude", "codex"), default="claude"
    )
    parser.add_argument(
        "--limit",
        default=None,
        help="Monthly limit (or set DECIDE_TOKENS_LIMIT). No plan default.",
    )
    parser.add_argument(
        "--unit",
        default=environ.get("DECIDE_TOKENS_UNIT", _DEFAULT_UNIT),
        help="Chart unit label (default: tokens).",
    )
    parser.add_argument(
        "--interval",
        default=environ.get("DECIDE_TOKENS_INTERVAL", _DEFAULT_INTERVAL),
        help="Cron interval; sets staleAfter to 2x (default: 30m).",
    )
    parser.add_argument(
        "--panel-id",
        help="Decide panel ID (default: tokens for Claude, codex-tokens for Codex).",
    )
    parser.add_argument(
        "--title",
        help="Override panel title.",
    )
    parser.add_argument(
        "--source",
        default=environ.get("DECIDE_TOKENS_SOURCE", _DEFAULT_SOURCE),
        help="Panel source label (default: tokens.sh).",
    )
    parser.add_argument(
        "--profile",
        default=environ.get("DECIDE_TOKENS_PROFILE", ""),
        help="Optional quotapace profile name.",
    )
    parser.add_argument(
        "--quotapace-window",
        default=environ.get("DECIDE_TOKENS_QUOTAPACE_WINDOW", ""),
        help="Optional quotapace window name (e.g. 30d, 7d).",
    )
    parser.add_argument(
        "--logs-dir",
        default=None,
        help="Override Claude projects directory or Codex home (CODEX_HOME or ~/.codex).",
    )
    parser.add_argument(
        "--quotapace-bin",
        default=environ.get("QUOTAPACE_BIN", "quotapace"),
        help="Path to quotapace binary.",
    )
    parser.add_argument(
        "--decide-bin",
        default=environ.get("DECIDE_BIN", "decide"),
        help="Path to decide binary.",
    )
    parser.add_argument(
        "--remote",
        default=environ.get("DECIDE_REMOTE", ""),
        help="Optional decide hub SSH target (--remote).",
    )
    parser.add_argument(
        "--now",
        default="",
        help="Override current UTC RFC 3339 time (for tests).",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Print panel payload JSON instead of calling decide.",
    )
    return parser


def main(
    argv: Sequence[str] | None = None,
    environ: Mapping[str, str] | None = None,
) -> int:
    """CLI entrypoint for the tokens panel writer."""
    env = os.environ if environ is None else environ
    parser = _build_parser(env)
    args = parser.parse_args(argv)

    try:
        stale_after = double_duration(args.interval)
        if args.provider == "claude":
            limit = resolve_limit(args.limit, env)
    except ValueError as err:
        print(f"tokens: {err}", file=sys.stderr)
        return 2

    now = (parse_rfc3339(args.now) if args.now else None) or dt.datetime.now(
        _UTC
    )
    if args.now and parse_rfc3339(args.now) is None:
        print(f"tokens: invalid --now timestamp {args.now!r}", file=sys.stderr)
        return 2

    if args.provider == "codex":
        profile = args.profile or "codex"
        status = fetch_quotapace_status(args.quotapace_bin, profile)
        home = (
            args.logs_dir
            or env.get("CODEX_HOME")
            or str(pathlib.Path(env.get("HOME") or "~") / ".codex")
        )
        data = build_codex_list(
            read_codex_daily_tokens(pathlib.Path(home).expanduser(), now),
            status,
            profile,
            now,
        )
        title = args.title or "Codex Tokens"
        panel_id = args.panel_id or _CODEX_PANEL_ID
        kind = "List"
    else:
        usage = fetch_claude_usage(args.quotapace_bin)
        qp_status = fetch_quotapace_status(args.quotapace_bin, args.profile)
        qp_cross = quotapace_crossing_at(
            qp_status, window=args.quotapace_window, now=now
        )
        logs_dir = (
            pathlib.Path(args.logs_dir)
            if args.logs_dir
            else default_logs_dir(env)
        )
        today = now.date()
        daily = read_daily_tokens(logs_dir, today.year, today.month, today)
        data = build_chart_data(
            daily,
            limit=limit,
            unit=args.unit,
            today=today,
            now=now,
            qp_crossing=qp_cross,
        )
        title = build_title(
            args.title or env.get("DECIDE_TOKENS_TITLE"), usage
        )
        panel_id = args.panel_id or env.get(
            "DECIDE_TOKENS_PANEL_ID", _DEFAULT_PANEL_ID
        )
        kind = "Chart"

    if args.dry_run:
        payload = {
            "id": panel_id,
            "title": title,
            "kind": kind,
            "data": data,
            "staleAfter": stale_after,
            "source": args.source,
        }
        print(json.dumps(payload, indent=2))
        return 0

    try:
        write_panel(
            decide_bin=args.decide_bin,
            remote=args.remote,
            panel_id=panel_id,
            title=title,
            data=data,
            stale_after=stale_after,
            source=args.source,
            kind=kind,
        )
    except (OSError, subprocess.CalledProcessError) as err:
        print(f"tokens: decide panel set failed: {err}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
