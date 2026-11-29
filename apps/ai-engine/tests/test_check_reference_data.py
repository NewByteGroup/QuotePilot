"""Tests for the offline RFQ reference snapshot preflight."""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

from server.check_reference_data import _main

ERROR = "Invalid or unreadable RFQ reference snapshot.\n"


def write_snapshot(path: Path) -> None:
    path.write_text(
        json.dumps(
            {
                "version": "2026-11-10",
                "locodes": ["NLRTM", "BRSSZ", "NLRTM"],
                "ncm": ["12345678", "87654321", "11111111"],
            }
        )
    )


def run_preflight(monkeypatch: pytest.MonkeyPatch, path: Path) -> None:
    monkeypatch.setattr(sys, "argv", ["check_reference_data", str(path)])
    _main()


def test_valid_snapshot_prints_version_and_unique_counts(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, capsys: pytest.CaptureFixture[str]
) -> None:
    path = tmp_path / "reference.json"
    write_snapshot(path)

    run_preflight(monkeypatch, path)

    captured = capsys.readouterr()
    assert captured.out == "Reference snapshot 2026-11-10: 2 LOCODEs, 3 NCM codes\n"
    assert captured.err == ""


@pytest.mark.parametrize(
    "content",
    [
        '{"sensitive":"malformed-input"',
        json.dumps(
            {
                "version": "1900-01-01",
                "locodes": ["NLRTM"],
                "ncm": ["12345678"],
            }
        ),
    ],
)
def test_invalid_snapshot_exits_without_reflecting_input(
    monkeypatch: pytest.MonkeyPatch,
    tmp_path: Path,
    capsys: pytest.CaptureFixture[str],
    content: str,
) -> None:
    path = tmp_path / "reference.json"
    path.write_text(content)

    with pytest.raises(SystemExit) as exc_info:
        run_preflight(monkeypatch, path)

    captured = capsys.readouterr()
    assert exc_info.value.code == 1
    assert captured.out == ""
    assert captured.err == ERROR
    assert "input" not in captured.err


def test_unreadable_snapshot_exits_without_reflecting_path(
    monkeypatch: pytest.MonkeyPatch, tmp_path: Path, capsys: pytest.CaptureFixture[str]
) -> None:
    path = tmp_path / "missing-sensitive-name.json"

    with pytest.raises(SystemExit) as exc_info:
        run_preflight(monkeypatch, path)

    captured = capsys.readouterr()
    assert exc_info.value.code == 1
    assert captured.out == ""
    assert captured.err == ERROR
    assert str(path) not in captured.err
