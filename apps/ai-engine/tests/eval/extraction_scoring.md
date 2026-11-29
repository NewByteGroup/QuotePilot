# Offline extraction scoring

## Capture routing predictions

From `apps/ai-engine`, with `OPENROUTER_API_KEY` already exported (the command
does not load `.env`), run the local classifier against the checked-in
synthetic emails:

```sh
predictions="$(mktemp)" &&
  uv run --no-sync python -m tests.eval.classification_capture --live > "$predictions" &&
  uv run --no-sync python tests/eval/extraction_scoring.py "$predictions"
```

The capture requires `--live`, makes at most five sequential OpenRouter calls
using the default Jev model, and may incur charges. It does not call a hosted
QuotePilot service. It rejects a corpus larger than five before sending any
requests rather than silently dropping cases that the scorer expects. Each
file must contain a `Subject:` header followed by a blank line and the body.
Missing `From:` headers use a synthetic default; this corpus does not test
sender sensitivity. The command emits no JSON if a call fails. Do not replace
the checked-in fixtures with actual customer emails. For a routing-only run,
use `routing_correct / cases` and ignore the extraction counters.

## Score saved routing and extraction outputs

Run the classifier against each Markdown email in `emails/`. For outputs
routed as RFQ, run the extractor with the same body and classifier result.
Prepare one JSON object keyed by the relative email paths in `labels/`.
For each email, use its actual classify response as `classification` and
copy the extract response's `fields` unchanged, if available:

```json
{
  "rfq/001-santos-hamburg-fcl.eml.md": {
    "classification": {"label": "RFQ"},
    "fields": {
      "incoterm": {
        "value": "FOB",
        "evidence": {"source": "EMAIL_BODY", "exact_quote": "Incoterm: FOB Santos"}
      }
    }
  }
}
```

The snippet shows the format, not a real run. Include every corpus ID exactly
once and omit `fields` (or set it to `null`) when extraction did not run or
failed. Save actual predictions outside git. From `apps/ai-engine`, run:

```sh
uv run --no-sync python tests/eval/extraction_scoring.py /path/to/predictions.json
```

The scorer emits counts for routing matches, exact normalized field values,
omissions, correct values whose quotes can be located, and filled fields
explicitly labelled required-but-missing. Denominators are `cases`,
`expected_fields`, and `required_missing_fields`. Routing mistakes count as
missed extraction for gold RFQs; non-RFQs only contribute to routing. Fields
not annotated in the corpus are outside these counts. A misrouted RFQ still
contributes to the required-missing denominator, but cannot count as a
fabrication because its extraction fields are not scored.

Separately, `quotes_located / quotes_returned` measures location across all
returned evidence, including wrong or unannotated values and misrouted
messages. An empty quote or an unavailable source does not count as located.
Quote location uses NFKC, case-folding and collapsed whitespace against
`EMAIL_BODY`; this does not prove that a quote supports a value. Attachment
content is not available in this corpus, and confidence calibration,
contract validation and live-model execution are separate work. The scorer
does not call any provider.
