package jobs

// connectorrun_checks.go — connector.run's S_conf gate (RFC-003 §4,
// issue #102): the deterministic checks that stand between a decoded
// ConnectorOutput and the immutable snapshot. Every check runs even
// after an earlier failure — check_results_json records the complete
// picture, not just the first fault — and a failed HARD check forces
// DEGRADED regardless of score. The §4 soft checks are unconfigured
// placeholders: recorded as not_evaluated so the audit shows they
// exist without dragging the score.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
)

// ---------------------------------------------------------------------------
// S_conf checks (RFC-003 §4) — deterministic, every outcome is data.
// ---------------------------------------------------------------------------

// connectorCheck is one S_conf check record — a check_results_json row.
type connectorCheck struct {
	Name   string `json:"name"`
	Hard   bool   `json:"hard"`
	Result string `json:"result"` // pass | fail | not_evaluated
	Detail string `json:"detail,omitempty"`
}

const (
	checkPass         = "pass"
	checkFail         = "fail"
	checkNotEvaluated = "not_evaluated"
)

// Check names — the audit vocabulary the ops surface and the healing
// loop read.
const (
	checkOutputSchema  = "output_schema"
	checkContentHash   = "content_hash"
	checkRequired      = "required_fields"
	checkSchemaVersion = "schema_version"
	checkKind          = "kind"
	checkRatesPresent  = "rates_present"
	checkRateRows      = "rate_rows_valid"
)

// maxCheckDetail bounds one check's detail string — engine text is
// untrusted and must not blow up check_results_json.
const maxCheckDetail = 300

// evaluateConnectorOutput runs the v1 hard checks over one decoded
// ConnectorOutput and returns the verified raw bytes alongside. Every
// check runs even after an earlier failure — check_results_json records
// the complete picture, not just the first fault.
func evaluateConnectorOutput(conn ConnectorRow, out *aiengine.ConnectorOutput) ([]byte, []connectorCheck) {
	raw, hashCheck := verifyConnectorContent(out)
	checks := []connectorCheck{
		hashCheck,
		requiredFieldsCheck(conn, out),
		schemaVersionCheck(out),
		kindCheck(out),
	}
	checks = append(checks, rateChecks(out)...)
	return raw, append(checks, softChecks()...)
}

// verifyConnectorContent decodes raw_content and re-computes its digest
// — the integrity check standing between the wire and the platform
// prefix (RFC-003 §3). The decoded bytes return either way; a failed
// check is data for the caller to degrade on, not an early error.
func verifyConnectorContent(out *aiengine.ConnectorOutput) ([]byte, connectorCheck) {
	raw, err := base64.StdEncoding.DecodeString(out.RawContent)
	if err != nil {
		return nil, failCheck(checkContentHash, fmt.Sprintf("raw_content is not base64: %s", err))
	}
	if len(raw) > maxConnectorContentBytes {
		return nil, failCheck(checkContentHash,
			fmt.Sprintf("raw_content is %d bytes, over the %d-byte cap", len(raw), maxConnectorContentBytes))
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != strings.ToLower(strings.TrimSpace(out.SourceContentHash)) {
		return raw, failCheck(checkContentHash, "content_hash_mismatch")
	}
	return raw, passCheck(checkContentHash)
}

// requiredFieldsCheck covers the fields the platform write path
// dereferences: the slug must equal the registry row the job ran (an
// answer for a different connector is a hard fail), parser_version and
// source_url feed the snapshot row verbatim, and fetched_at must parse
// RFC 3339 — it becomes scraped_at.
func requiredFieldsCheck(conn ConnectorRow, out *aiengine.ConnectorOutput) connectorCheck {
	fail := func(detail string) connectorCheck { return failCheck(checkRequired, detail) }
	switch {
	case strings.TrimSpace(out.ConnectorSlug) == "":
		return fail("connector_slug is required")
	case out.ConnectorSlug != conn.Slug:
		return fail(fmt.Sprintf("connector_slug %q does not match the run's connector %q", out.ConnectorSlug, conn.Slug))
	case strings.TrimSpace(out.ParserVersion) == "":
		return fail("parser_version is required")
	case strings.TrimSpace(out.SourceURL) == "":
		return fail("source_url is required")
	case strings.TrimSpace(out.FetchedAt) == "":
		return fail("fetched_at is required")
	}
	if _, err := time.Parse(time.RFC3339, out.FetchedAt); err != nil {
		return fail(fmt.Sprintf("fetched_at %q is not RFC 3339", out.FetchedAt))
	}
	return passCheck(checkRequired)
}

// schemaVersionCheck pins the v1 envelope discriminator — a connector
// emitting anything else produced a shape core cannot wrap.
func schemaVersionCheck(out *aiengine.ConnectorOutput) connectorCheck {
	if out.SchemaVersion != snapshotSchemaV1 {
		return failCheck(checkSchemaVersion,
			fmt.Sprintf("schema_version %q, expected %q", out.SchemaVersion, snapshotSchemaV1))
	}
	return passCheck(checkSchemaVersion)
}

// kindCheck requires the emitted kind — v1 sources emit
// terminal_storage_bands; the value rides verbatim into the envelope, so
// the check pins presence, not the v1 vocabulary (issue #102 hard list).
func kindCheck(out *aiengine.ConnectorOutput) connectorCheck {
	if strings.TrimSpace(out.Kind) == "" {
		return failCheck(checkKind, "kind is required")
	}
	return passCheck(checkKind)
}

// rateChecks covers the rates array in two steps: rates_present needs a
// non-empty JSON array, rate_rows_valid needs every element to decode as
// a contract row and satisfy parseRateRow's domains — the same rules the
// snapshot decoder applies at read time, so emit and consume can never
// drift apart.
func rateChecks(out *aiengine.ConnectorOutput) []connectorCheck {
	var rows []json.RawMessage
	if err := json.Unmarshal(out.Rates, &rows); err != nil {
		return []connectorCheck{
			failCheck(checkRatesPresent, fmt.Sprintf("rates is not a JSON array: %s", err)),
			{Name: checkRateRows, Hard: true, Result: checkNotEvaluated, Detail: "rates did not decode"},
		}
	}
	if len(rows) == 0 {
		return []connectorCheck{
			failCheck(checkRatesPresent, "rates must hold at least one row"),
			{Name: checkRateRows, Hard: true, Result: checkNotEvaluated, Detail: "no rows to validate"},
		}
	}
	checks := []connectorCheck{passCheck(checkRatesPresent)}
	for i, raw := range rows {
		var r snapshotRate
		if err := json.Unmarshal(raw, &r); err != nil {
			return append(checks, failCheck(checkRateRows,
				fmt.Sprintf("rate %d: does not decode: %s", i, err)))
		}
		if _, err := parseRateRow(r); err != nil {
			return append(checks, failCheck(checkRateRows,
				fmt.Sprintf("rate %d: %s", i, err)))
		}
	}
	return append(checks, passCheck(checkRateRows))
}

// softChecks are the RFC-003 §4 weighted checks pending configuration —
// recorded so check_results_json documents they exist and were not part
// of this run's score (issue #102 implements the hard set only).
func softChecks() []connectorCheck {
	return []connectorCheck{
		{Name: "structure_signature_stability", Hard: false, Result: checkNotEvaluated,
			Detail: "weights pending — RFC-003 §4 config placeholder"},
		{Name: "change_vs_previous", Hard: false, Result: checkNotEvaluated,
			Detail: "per-key change bounds pending — RFC-003 §4 config placeholder"},
		{Name: "page_freshness", Hard: false, Result: checkNotEvaluated,
			Detail: "freshness window per source kind pending — RFC-003 §5 config placeholder"},
	}
}

// failedOutputChecks is the check list for an output that never decoded:
// the schema-match hard check (RFC-003 §4's first row) fails and the
// rest stay not_evaluated — nothing else can run without a payload.
func failedOutputChecks(detail string) []connectorCheck {
	hard := []connectorCheck{
		{Name: checkOutputSchema, Hard: true, Result: checkFail, Detail: detail},
		{Name: checkContentHash, Hard: true, Result: checkNotEvaluated},
		{Name: checkRequired, Hard: true, Result: checkNotEvaluated},
		{Name: checkSchemaVersion, Hard: true, Result: checkNotEvaluated},
		{Name: checkKind, Hard: true, Result: checkNotEvaluated},
		{Name: checkRatesPresent, Hard: true, Result: checkNotEvaluated},
		{Name: checkRateRows, Hard: true, Result: checkNotEvaluated},
	}
	return append(hard, softChecks()...)
}

// connectorScore is S_conf over the EVALUATED checks: passed/total.
// not_evaluated rows (the soft placeholders) leave the denominator —
// placeholder checks must not pin the score below 1 while their weights
// are unconfigured.
func connectorScore(checks []connectorCheck) decimal.Decimal {
	var total, passed int
	for _, c := range checks {
		if c.Result == checkNotEvaluated {
			continue
		}
		total++
		if c.Result == checkPass {
			passed++
		}
	}
	if total == 0 {
		return decimal.Zero
	}
	return decimal.NewFromInt(int64(passed)).Div(decimal.NewFromInt(int64(total)))
}

// hardFailed reports whether any hard check failed — the deterministic
// DEGRADED trigger (RFC-003 §4: a failed hard check forces DEGRADED
// regardless of score).
func hardFailed(checks []connectorCheck) bool {
	for _, c := range checks {
		if c.Hard && c.Result == checkFail {
			return true
		}
	}
	return false
}

// passCheck / failCheck build one hard-check record.
func passCheck(name string) connectorCheck {
	return connectorCheck{Name: name, Hard: true, Result: checkPass}
}

func failCheck(name, detail string) connectorCheck {
	return connectorCheck{Name: name, Hard: true, Result: checkFail, Detail: truncate(detail, maxCheckDetail)}
}
