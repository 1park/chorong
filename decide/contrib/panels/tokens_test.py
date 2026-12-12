"""Unit tests for the decide tokens panel writer."""

import datetime as dt
import json
import pathlib
import sys

import pytest
import tokens


def test_parse_limit_requires_explicit_value() -> None:
    """No default limit exists; missing or invalid limits fail."""
    with pytest.raises(ValueError, match="limit"):
        tokens.resolve_limit(None, {})
    with pytest.raises(ValueError, match="positive"):
        tokens.resolve_limit("0", {})
    with pytest.raises(ValueError, match="positive"):
        tokens.resolve_limit("-5", {})
    with pytest.raises(ValueError, match="finite"):
        tokens.resolve_limit("nan", {})
    assert tokens.resolve_limit(None, {"DECIDE_TOKENS_LIMIT": "2500000"}) == (
        2500000.0
    )
    assert tokens.resolve_limit("1000000", {"DECIDE_TOKENS_LIMIT": "50"}) == (
        1000000.0
    )


def test_double_interval_duration() -> None:
    """StaleAfter is twice the cron interval in Go duration syntax."""
    assert tokens.double_duration("30m") == "1h"
    assert tokens.double_duration("15m") == "30m"
    assert tokens.double_duration("1h30m") == "3h"
    assert tokens.double_duration("45s") == "1m30s"
    assert tokens.double_duration("1d") == "48h"
    with pytest.raises(ValueError, match="duration"):
        tokens.double_duration("0s")


def test_quotapace_crossing_at_prefers_window_and_anchor() -> None:
    """Projection timestamp uses quotapace's anchor plus hoursTo100."""
    snap = {
        "version": 1,
        "now": "2026-11-26T12:00:00Z",
        "profiles": [
            {
                "profile": "work",
                "windows": [
                    {
                        "window": "30d",
                        "latest": {"source": "plugin:codex"},
                        "projection": {"hoursTo100": 1},
                    },
                    {
                        "window": "5h",
                        "projection": {
                            "at": "2026-11-26T11:00:00Z",
                            "hoursTo100": 4.0,
                        },
                    },
                    {
                        "window": "7d",
                        "projection": {
                            "at": "2026-11-26T10:00:00Z",
                            "hoursTo100": 48.5,
                        },
                    },
                ],
            }
        ],
    }
    got = tokens.quotapace_crossing_at(snap)
    assert got == dt.datetime(2026, 11, 28, 10, 30, 0, tzinfo=dt.UTC)
    assert tokens.quotapace_crossing_at(snap, window="5h") == dt.datetime(
        2026, 11, 26, 15, 0, 0, tzinfo=dt.UTC
    )


def test_read_daily_tokens_dedupes_streaming_and_filters_month(
    tmp_path: pathlib.Path,
) -> None:
    """Streaming assistant chunks share message.id and are counted once."""
    proj = tmp_path / "proj-a"
    proj.mkdir()
    lines = [
        json.dumps(
            {
                "type": "assistant",
                "timestamp": "2026-10-31T23:59:00Z",
                "message": {
                    "id": "msg_prev",
                    "usage": {"input_tokens": 999, "output_tokens": 1},
                },
            }
        ),
        json.dumps(
            {
                "type": "assistant",
                "timestamp": "2026-11-24T10:00:00Z",
                "message": {
                    "id": "msg_1",
                    "usage": {"input_tokens": 100, "output_tokens": 10},
                },
            }
        ),
        json.dumps(
            {
                "type": "assistant",
                "timestamp": "2026-11-24T10:00:05Z",
                "message": {
                    "id": "msg_1",
                    "usage": {
                        "input_tokens": 100,
                        "output_tokens": 50,
                        "cache_read_input_tokens": 200,
                        "cache_creation_input_tokens": 50,
                    },
                },
            }
        ),
        "{broken-json-line",
        json.dumps(
            {
                "type": "assistant",
                "timestamp": "2026-11-26T08:00:00Z",
                "message": {
                    "id": "msg_2",
                    "usage": {"input_tokens": 300, "output_tokens": 100},
                },
            }
        ),
    ]
    (proj / "sess1.jsonl").write_text("\n".join(lines) + "\n")

    daily = tokens.read_daily_tokens(tmp_path, 2026, 11, dt.date(2026, 11, 26))
    assert daily == {
        dt.date(2026, 11, 24): 400,
        dt.date(2026, 11, 26): 400,
    }


def test_build_chart_data_uses_quotapace_and_fills_days() -> None:
    """Chart series accumulates daily tokens and includes projection."""
    now = dt.datetime(2026, 11, 26, 12, 0, 0, tzinfo=dt.UTC)
    qp_cross = dt.datetime(2026, 11, 29, 6, 0, 0, tzinfo=dt.UTC)
    daily = {
        dt.date(2026, 11, 24): 1000,
        dt.date(2026, 11, 26): 500,
    }
    chart = tokens.build_chart_data(
        daily,
        limit=5000.0,
        unit="tokens",
        today=now.date(),
        now=now,
        qp_crossing=qp_cross,
    )
    assert chart == {
        "series": [
            {"t": "2026-11-24", "v": 1000},
            {"t": "2026-11-25", "v": 1000},
            {"t": "2026-11-26", "v": 1500},
        ],
        "unit": "tokens",
        "limit": 5000.0,
        "projection": {"to": 5000.0, "at": "2026-11-29T06:00:00Z"},
    }


def test_build_chart_data_linear_fallback_when_quotapace_absent() -> None:
    """When quotapace has no projection, daily pace estimates crossing."""
    now = dt.datetime(2026, 11, 25, 12, 0, 0, tzinfo=dt.UTC)
    daily = {dt.date(2026, 11, 25): 500}
    chart = tokens.build_chart_data(
        daily,
        limit=1000.0,
        unit="tokens",
        today=now.date(),
        now=now,
        qp_crossing=None,
    )
    assert chart["projection"]["to"] == 1000.0
    assert chart["projection"]["at"] == "2026-11-26T00:00:00Z"


def test_build_title_with_claude_usage() -> None:
    """Default title incorporates claude-usage percentages when present."""
    usage = {"planName": "Team", "fiveHour": 2, "sevenDay": 12}
    assert tokens.build_title(None, usage) == "Tokens (5h 2%, 7d 12%)"
    frac_usage = {
        "planName": "Team",
        "fiveHour": 2.4,
        "sevenDay": 33.3,
        "fetchedAt": "2026-11-26T12:00:00Z",
        "source": "keychain:/Users/alice/.claude",
    }
    assert tokens.build_title(None, frac_usage) == "Tokens (5h 2.4%, 7d 33.3%)"
    assert tokens.build_title("Custom Title", usage) == "Custom Title"
    assert tokens.build_title(None, None) == "Tokens"


def _rollout_meta(thread: str, *, fork: str = "") -> dict:
    return {
        "type": "session_meta",
        "timestamp": "2026-11-25T01:00:00Z",
        "payload": {"id": thread, "forked_from_id": fork},
    }


def _token_count(timestamp: str, total: int, last: int) -> dict:
    return {
        "type": "event_msg",
        "timestamp": timestamp,
        "payload": {
            "type": "token_count",
            "info": {
                "total_token_usage": {"total_tokens": total},
                "last_token_usage": {"total_tokens": last},
            },
        },
    }


def _write_rollout(root: pathlib.Path, name: str, *events: dict) -> None:
    path = root / f"rollout-{name}.jsonl"
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text("".join(json.dumps(event) + "\n" for event in events))


def test_codex_daily_counts_rollout_copies_and_quota_replays_once(
    tmp_path,
) -> None:
    base = _token_count("2026-10-31T23:55:00Z", 5, 5)
    first = _token_count("2026-11-01T00:05:00Z", 15, 10)
    replay = _token_count("2026-11-01T00:10:00Z", 15, 10)
    second = _token_count("2026-11-01T00:15:00Z", 25, 10)
    third = _token_count("2026-11-01T00:20:00Z", 40, 10)
    future = _token_count("2026-11-02T13:00:00Z", 50, 10)
    a = _rollout_meta("thread-a")
    _write_rollout(tmp_path / "sessions", "a", a, base, first, replay, second)
    _write_rollout(
        tmp_path / "archived_sessions",
        "a-copy",
        a,
        base,
        first,
        replay,
        second,
        third,
        future,
    )
    _write_rollout(
        tmp_path / "sessions", "b", _rollout_meta("thread-b"), first, second
    )
    _write_rollout(tmp_path / "sessions", "no-id", second, third)
    now = dt.datetime(2026, 11, 2, 12, tzinfo=dt.UTC)
    assert tokens.read_codex_daily_tokens(tmp_path, now) == {
        dt.date(2026, 11, 1): 45
    }


def test_codex_daily_uses_inherited_baseline_and_explicit_reset(
    tmp_path,
) -> None:
    parent = _rollout_meta("parent")
    base = _token_count("2026-11-24T23:50:00Z", 100, 100)
    _write_rollout(tmp_path / "sessions", "parent", parent, base)
    _write_rollout(
        tmp_path / "sessions",
        "child",
        _rollout_meta("child", fork="parent"),
        parent,
        base,
        _token_count("2026-11-25T01:05:00Z", 100, 100),
        _token_count("2026-11-25T01:10:00Z", 110, 10),
        _token_count("2026-11-25T01:15:00Z", 7, 7),
        _token_count("2026-11-25T01:20:00Z", 7, 7),
        _token_count("2026-11-26T01:00:00Z", 30, 6),
        _token_count("2026-11-26T02:00:00Z", 40, 10),
    )
    now = dt.datetime(2026, 11, 26, 12, tzinfo=dt.UTC)
    assert tokens.read_codex_daily_tokens(tmp_path, now) == {
        dt.date(2026, 11, 24): 100,
        dt.date(2026, 11, 25): 17,
        dt.date(2026, 11, 26): 16,
    }


def test_codex_fork_first_new_count_and_zero_baseline(tmp_path) -> None:
    parent = _rollout_meta("parent")
    copied = _token_count("2026-11-24T23:50:00Z", 100, 100)
    copied_after_fork = _token_count("2026-11-25T02:00:00Z", 103, 3)
    _write_rollout(
        tmp_path / "sessions", "parent", parent, copied, copied_after_fork
    )
    _write_rollout(
        tmp_path / "sessions",
        "child",
        _rollout_meta("child", fork="parent"),
        _token_count("2026-11-25T02:00:00.123456789+01:00", 15, 15),
        _token_count("2026-11-25T01:15:00Z", 0, 0),
        _token_count("2026-11-25T01:20:00Z", 8, 6),
        _token_count("2026-11-25T01:21:00", 22, 14),
    )
    _write_rollout(
        tmp_path / "archived_sessions",
        "child-copy",
        _rollout_meta("other-child", fork="parent"),
        parent,
        copied,
        copied_after_fork,
    )
    now = dt.datetime(2026, 11, 25, 12, tzinfo=dt.UTC)
    assert tokens.read_codex_daily_tokens(tmp_path, now) == {
        dt.date(2026, 11, 24): 100,
        dt.date(2026, 11, 25): 26,
    }


def test_codex_panel_has_its_own_profile_and_missing_days(
    tmp_path, monkeypatch, capsys
):
    def quota(source, percent):
        return {
            "source": source,
            "percent": percent,
            "at": "2026-11-26T11:00:00Z",
            "resetsAt": "2026-11-26T14:00:00Z",
        }

    def fetch_status(binary, profile):
        assert profile == "codex-work"
        return {
            "profiles": [
                {
                    "profile": "other-codex",
                    "windows": [
                        {
                            "window": "7d",
                            "state": "green",
                            "latest": quota("plugin:codex", 10),
                        },
                    ],
                },
                {
                    "profile": profile,
                    "windows": [
                        {
                            "window": "5h",
                            "state": "green",
                            "latest": quota("codex-session", 0),
                        },
                        {
                            "window": "7d",
                            "state": "green",
                            "latest": quota("claude-json", 77),
                        },
                    ],
                },
            ],
        }

    def fail_collect(*args):
        pytest.fail("Codex panel called the Claude collector")

    monkeypatch.setattr(tokens, "fetch_quotapace_status", fetch_status)
    monkeypatch.setattr(tokens, "fetch_claude_usage", fail_collect)
    assert (
        tokens.main(
            [
                "--provider",
                "codex",
                "--profile",
                "codex-work",
                "--dry-run",
                "--now",
                "2026-11-26T12:00:00Z",
            ],
            {"CODEX_HOME": str(tmp_path), "DECIDE_TOKENS_PANEL_ID": "tokens"},
        )
        == 0
    )
    panel = json.loads(capsys.readouterr().out)
    assert panel["id"] == "codex-tokens"
    assert panel["title"] == "Codex Tokens"
    assert panel["data"]["rows"] == [
        {"label": "Account quota · 5h", "value": "0% used"},
        {"label": "Account quota · 7d", "value": "No data"},
        {"label": "Local usage (UTC)", "value": "No data this month"},
    ]


@pytest.mark.parametrize(
    ("observed", "reset", "expected"),
    [
        ("2026-11-26T11:00:00Z", "2026-11-26T12:00:00Z", "No data"),
        ("2026-11-26T12:01:00Z", "2026-11-26T18:00:00Z", "No data"),
        ("2026-11-26T05:59:59Z", "2026-11-26T18:00:00Z", "No data"),
        ("2026-11-26T06:00:00Z", "2026-11-26T18:00:00Z", "50% used"),
    ],
)
def test_codex_quota_uses_actual_reading_freshness(
    observed, reset, expected
) -> None:
    now = dt.datetime(2026, 11, 26, 12, tzinfo=dt.UTC)
    status = {
        "profiles": [
            {
                "profile": "codex-test",
                "windows": [
                    {
                        "window": "7d",
                        "state": "green",
                        "plan": {"resetsAt": "2026-12-01T00:00:00Z"},
                        "latest": {
                            "source": "codex-session",
                            "percent": 50,
                            "at": observed,
                            "resetsAt": reset,
                        },
                    }
                ],
            }
        ],
    }
    assert tokens.build_codex_list({}, status, "codex-test", now)["rows"][
        1
    ] == {"label": "Account quota · 7d", "value": expected}


if __name__ == "__main__":
    sys.exit(pytest.main([__file__, *sys.argv[1:]]))
