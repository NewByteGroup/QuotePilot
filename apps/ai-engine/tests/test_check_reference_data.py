"""Tests for the offline RFQ reference snapshot preflight."""

from __future__ import annotations

import json
import sys
from functools import partial

import pytest

from server import check_reference_data

ERROR = "Invalid or unreadable RFQ reference snapshot.\n"


class FakeSnapshotPath:
    def __init__(self, path: str, snapshots: dict[str, bytes]) -> None:
        self.path = path
        self.snapshots = snapshots

    def read_bytes(self) -> bytes:
        if self.path not in self.snapshots:
            raise FileNotFoundError(self.path)
        return self.snapshots[self.path]


def run_preflight(
    monkeypatch: pytest.MonkeyPatch, path: str, snapshots: dict[str, bytes]
) -> None:
    monkeypatch.setattr(
        check_reference_data, "Path", partial(FakeSnapshotPath, snapshots=snapshots)
    )
    monkeypatch.setattr(sys, "argv", ["check_reference_data", path])
    check_reference_data._main()


def test_valid_snapshot_prints_version_and_unique_counts(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    path = "reference.json"
    snapshot = json.dumps(
        {
            "version": "2026-11-10",
            "locodes": ["NLRTM", "BRSSZ", "NLRTM"],
            "ncm": ["12345678", "87654321", "11111111"],
        }
    ).encode()

    run_preflight(monkeypatch, path, {path: snapshot})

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
    capsys: pytest.CaptureFixture[str],
    content: str,
) -> None:
    path = "reference.json"

    with pytest.raises(SystemExit) as exc_info:
        run_preflight(monkeypatch, path, {path: content.encode()})

    captured = capsys.readouterr()
    assert exc_info.value.code == 1
    assert captured.out == ""
    assert captured.err == ERROR
    assert "input" not in captured.err


def test_unreadable_snapshot_exits_without_reflecting_path(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    path = "missing-sensitive-name.json"

    with pytest.raises(SystemExit) as exc_info:
        run_preflight(monkeypatch, path, {})

    captured = capsys.readouterr()
    assert exc_info.value.code == 1
    assert captured.out == ""
    assert captured.err == ERROR
    assert path not in captured.err
