import json
import sys
from dataclasses import replace
from pathlib import Path

import httpx
import pytest

from connectors.openrouter import OpenRouterClient
from tests.eval import classification_capture
from tests.eval.classification_capture import _main
from tests.eval.extraction_scoring import (
    CORPUS,
    Example,
    load_corpus,
    parse_predictions,
)
from tests.helpers import FakeOpenRouterTransport, fixture_text


def test_cli_requires_explicit_live_opt_in(monkeypatch: pytest.MonkeyPatch) -> None:
    def refuse_client() -> OpenRouterClient:
        pytest.fail("client construction is not allowed without --live")

    monkeypatch.setattr(OpenRouterClient, "from_env", staticmethod(refuse_client))
    monkeypatch.setattr(sys, "argv", ["classification_capture"])
    with pytest.raises(SystemExit) as error:
        _main()
    assert error.value.code == 2


def test_capture_uses_real_adapter_and_emits_scorer_input(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    transport = FakeOpenRouterTransport(
        decisions_body=fixture_text("openrouter", "new", "inbox_decisions_200.json")
    )
    _configure_cli(monkeypatch, transport)
    assert _main() == 0
    rows = load_corpus(CORPUS)
    output = parse_predictions(capsys.readouterr().out.encode())
    assert set(output) == {row.gold.email for row in rows}
    assert all(
        row.classification.label == "RFQ" and row.fields is None
        for row in output.values()
    )
    assert len(transport.decisions_requests) == len(rows)
    _assert_email_projection(rows, transport.decisions_requests)


def _assert_email_projection(
    rows: list[Example], requests: list[httpx.Request]
) -> None:
    for row, sent in zip(rows, requests, strict=True):
        email = json.loads(sent.content)["state"]["untrusted_email"]
        headers, _, body = row.body.partition("\n\n")
        assert email["body_text"] == body
        assert f"Subject: {email['subject']}" in headers.splitlines()
        assert row.gold.email not in sent.content.decode()


def test_provider_failure_emits_no_partial_predictions(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str]
) -> None:
    transport = FailSecondDecisionTransport(
        decisions_body=fixture_text("openrouter", "new", "inbox_decisions_200.json")
    )
    _configure_cli(monkeypatch, transport)
    with pytest.raises(SystemExit) as error:
        _main()
    assert error.value.code == 1
    output = capsys.readouterr()
    assert output.out == ""
    assert "OpenRouterAuthError" in output.err
    assert len(transport.decisions_requests) == 2


class FailSecondDecisionTransport(FakeOpenRouterTransport):
    async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
        if self.decisions_requests:
            self.decisions_status = 401
        return await super().handle_async_request(request)


@pytest.mark.parametrize("invalid", ["too_many", "bad_headers"])
def test_bad_corpus_fails_before_provider_requests(
    monkeypatch: pytest.MonkeyPatch, capsys: pytest.CaptureFixture[str], invalid: str
) -> None:
    rows = load_corpus(CORPUS)
    if invalid == "too_many":
        rows.append(rows[0])
    else:
        rows[-1] = replace(rows[-1], body="Missing headers")
    transport = FakeOpenRouterTransport()
    _configure_cli(monkeypatch, transport)
    monkeypatch.setattr(classification_capture, "load_corpus", FakeCorpusLoader(rows))
    with pytest.raises(SystemExit) as error:
        _main()
    assert error.value.code == 1
    result = capsys.readouterr()
    expected = _input_error(rows, invalid)
    assert expected in result.err
    assert result.out == ""
    assert not transport.decisions_requests


class FakeCorpusLoader:
    def __init__(self, rows: list[Example]) -> None:
        self._rows = rows

    def __call__(self, _path: Path) -> list[Example]:
        return self._rows


def _input_error(rows: list[Example], invalid: str) -> str:
    if invalid == "too_many":
        return "corpus has 6 cases"
    return f"{rows[-1].gold.email}: expected a Subject header"


def _configure_cli(
    monkeypatch: pytest.MonkeyPatch, transport: FakeOpenRouterTransport
) -> None:
    def client() -> OpenRouterClient:
        return OpenRouterClient("test-key", transport=transport)

    monkeypatch.setattr(OpenRouterClient, "from_env", staticmethod(client))
    monkeypatch.setattr(sys, "argv", ["classification_capture", "--live"])
