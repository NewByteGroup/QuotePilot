# Offline extraction scoring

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
