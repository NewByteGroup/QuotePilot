package jobs_test

// Unit tests for connector.run (issue #102): the S_conf hard-check gate,
// the publish/degrade split and the legal-edge status walk. Fakes are
// named types — the catalog, runner and platform seams each get one —
// matching the fakeAIEngine precedent.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// ---------------------------------------------------------------------------
// Named fakes for the worker's three seams.
// ---------------------------------------------------------------------------

// fakeConnectorCatalog answers the registry reads from fixtures.
type fakeConnectorCatalog struct {
	row      jobs.ConnectorRow
	found    bool
	connErr  error
	runnable []jobs.ConnectorRow
	listErr  error
}

func (f *fakeConnectorCatalog) Connector(context.Context, uuid.UUID) (jobs.ConnectorRow, bool, error) {
	return f.row, f.found, f.connErr
}

func (f *fakeConnectorCatalog) RunnableConnectors(context.Context) ([]jobs.ConnectorRow, error) {
	return f.runnable, f.listErr
}

// fakeConnectorRunner answers RunConnector from fixtures and records the
// slug the worker asked for.
type fakeConnectorRunner struct {
	out      *aiengine.ConnectorOutput
	err      error
	calls    int
	lastSlug string
}

func (f *fakeConnectorRunner) RunConnector(_ context.Context, slug string) (*aiengine.ConnectorOutput, error) {
	f.calls++
	f.lastSlug = slug
	if f.err != nil {
		return nil, f.err
	}
	return f.out, nil
}

// statusUpdate records one platform_update_connector_status call.
type statusUpdate struct {
	Slug   string
	Status string
	Score  string
}

// fakeConnectorWriter records the provisioned-function calls the tx ran.
type fakeConnectorWriter struct {
	insertID  uuid.UUID
	inserts   []jobs.PublicSnapshotInsert
	statuses  []statusUpdate
	insertErr error
	statusErr error
}

func (f *fakeConnectorWriter) InsertPublicSnapshot(_ context.Context, p jobs.PublicSnapshotInsert) (uuid.UUID, error) {
	if f.insertErr != nil {
		return uuid.Nil, f.insertErr
	}
	f.inserts = append(f.inserts, p)
	return f.insertID, nil
}

func (f *fakeConnectorWriter) UpdateConnectorStatus(_ context.Context, slug, status string, score decimal.Decimal) error {
	if f.statusErr != nil {
		return f.statusErr
	}
	f.statuses = append(f.statuses, statusUpdate{Slug: slug, Status: status, Score: score.String()})
	return nil
}

// fakeConnectorPlatform invokes fn with its writer — the tx boundary the
// worker needs is the call itself.
type fakeConnectorPlatform struct {
	writer  *fakeConnectorWriter
	txErr   error
	txCalls int
}

func (f *fakeConnectorPlatform) InConnectorTx(ctx context.Context, fn func(context.Context, jobs.ConnectorWriter) error) error {
	f.txCalls++
	if f.txErr != nil {
		return f.txErr
	}
	return fn(ctx, f.writer)
}

// ---------------------------------------------------------------------------
// Fixtures and the worker rig.
// ---------------------------------------------------------------------------

var (
	connectorID  = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	connectorRaw = "# Terminal storage\n| BRSSZ | 150 USD |\n"
	fetchStamp   = "2026-06-01T12:00:00Z"
	workerClock  = func() time.Time { return time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC) }
)

// connectorRow builds the registry row the catalog returns.
func connectorRow(status string) jobs.ConnectorRow {
	return jobs.ConnectorRow{
		ID: connectorID, Slug: "santos_terminal", Status: status,
		TargetURL: "https://example.com/rates",
	}
}

// connectorOutput builds a contract-valid ConnectorOutput over the given
// raw bytes — the hash and base64 are computed so only deliberate edits
// break the checks.
func connectorOutput(t *testing.T, raw string) *aiengine.ConnectorOutput {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	return &aiengine.ConnectorOutput{
		ConnectorSlug:     "santos_terminal",
		ParserVersion:     "1.2.0",
		SourceURL:         "https://example.com/rates",
		FetchedAt:         fetchStamp,
		SourceContentHash: hex.EncodeToString(sum[:]),
		RawContent:        base64.StdEncoding.EncodeToString([]byte(raw)),
		SchemaVersion:     "1",
		Kind:              "terminal_storage_bands",
		Rates: json.RawMessage(
			`[{"location":"brssz","cif_min":"0","cif_max":"1000","period_days":7,"amount":"150.00","currency":"usd"}]`),
		Diagnostics: aiengine.ConnectorDiagnostics{RowsFound: 1, StructureSignature: "table-3col"},
	}
}

// newRunRig assembles the worker on the named fakes.
func newRunRig(status string, out *aiengine.ConnectorOutput, engineErr error) (*jobs.ConnectorRunWorker, *fakeConnectorRunner, *fakeConnectorWriter, *fakeConnectorPlatform, *platform.FakeStorage) {
	cat := &fakeConnectorCatalog{row: connectorRow(status), found: true}
	runner := &fakeConnectorRunner{out: out, err: engineErr}
	writer := &fakeConnectorWriter{insertID: uuid.New()}
	txs := &fakeConnectorPlatform{writer: writer}
	store := platform.NewFakeStorage()
	w := jobs.NewConnectorRunWorker(cat, txs, runner, store, workerClock)
	return w, runner, writer, txs, store
}

func runJob() *river.Job[jobs.ConnectorRunArgs] {
	return &river.Job[jobs.ConnectorRunArgs]{Args: jobs.ConnectorRunArgs{ConnectorID: connectorID}}
}

// envelopeOf decodes the inserted extracted_rates_json.
func envelopeOf(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var env map[string]any
	require.NoError(t, json.Unmarshal(raw, &env))
	return env
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// TestConnectorRunHealthyPublishes is the happy path: a valid output on a
// HEALTHY connector stores the raw bytes, inserts the snapshot with the
// verbatim envelope, and makes NO status call — HEALTHY -> HEALTHY is a
// refused edge, so the worker must not ask for it.
func TestConnectorRunHealthyPublishes(t *testing.T) {
	out := connectorOutput(t, connectorRaw)
	w, runner, writer, _, store := newRunRig("HEALTHY", out, nil)

	require.NoError(t, w.Work(context.Background(), runJob()))

	assert.Equal(t, "santos_terminal", runner.lastSlug)
	wantKey := "connectors/santos_terminal/" + out.SourceContentHash + ".md"
	assert.Equal(t, []string{wantKey}, store.Keys(), "content-addressed raw key")
	body, err := store.Get(context.Background(), wantKey)
	require.NoError(t, err)
	assert.Equal(t, connectorRaw, string(body), "the stored object is the decoded raw_content")

	require.Len(t, writer.inserts, 1)
	ins := writer.inserts[0]
	assert.Equal(t, "santos_terminal", ins.ConnectorSlug)
	assert.Equal(t, "1.2.0", ins.ParserVersion)
	assert.Equal(t, "https://example.com/rates", ins.SourceURL)
	assert.Equal(t, out.SourceContentHash, ins.RawMarkdownHash)
	assert.Equal(t, wantKey, ins.StorageKey)
	assert.Equal(t, "1", ins.ConfidenceScore.String(), "all evaluated checks passed")
	env := envelopeOf(t, ins.ExtractedRates)
	assert.Equal(t, "1", env["schema_version"], "the string discriminator rides verbatim")
	assert.Equal(t, "terminal_storage_bands", env["kind"])
	assert.JSONEq(t, string(out.Rates), mustJSON(t, env["rates"]),
		"the rates bytes pass through unmodified")
	wantScraped, _ := time.Parse(time.RFC3339, fetchStamp)
	assert.Equal(t, wantScraped, ins.ScrapedAt)

	assert.Empty(t, writer.statuses,
		"HEALTHY -> HEALTHY is not a legal edge — the worker must skip the call")
}

// TestConnectorRunCheckResultsRecorded pins check_results_json's shape:
// every hard check carries its name and pass result, and the RFC-003 §4
// soft placeholders read not_evaluated — they exist but scored nothing.
func TestConnectorRunCheckResultsRecorded(t *testing.T) {
	w, _, writer, _, _ := newRunRig("HEALTHY", connectorOutput(t, connectorRaw), nil)
	require.NoError(t, w.Work(context.Background(), runJob()))
	require.Len(t, writer.inserts, 1)

	var checks []map[string]any
	require.NoError(t, json.Unmarshal(writer.inserts[0].CheckResults, &checks))
	byName := map[string]map[string]any{}
	for _, c := range checks {
		byName[c["name"].(string)] = c
	}
	for _, name := range []string{
		"content_hash", "required_fields", "schema_version", "kind", "rates_present", "rate_rows_valid",
	} {
		assert.Equal(t, "pass", byName[name]["result"], name)
		assert.Equal(t, true, byName[name]["hard"], name)
	}
	for _, name := range []string{"structure_signature_stability", "change_vs_previous", "page_freshness"} {
		assert.Equal(t, "not_evaluated", byName[name]["result"],
			"soft check %s is a configured placeholder, not a pass", name)
	}
}

// TestConnectorRunHashMismatchDegrades: a claimed hash that does not match
// the decoded bytes is the integrity hard check failing — the connector
// goes DEGRADED and no snapshot is written (issue #102 step 6).
func TestConnectorRunHashMismatchDegrades(t *testing.T) {
	out := connectorOutput(t, connectorRaw)
	out.SourceContentHash = "0000000000000000000000000000000000000000000000000000000000000000"
	w, _, writer, _, store := newRunRig("HEALTHY", out, nil)

	require.NoError(t, w.Work(context.Background(), runJob()))

	assert.Empty(t, store.Keys(), "a failed run writes no object")
	assert.Empty(t, writer.inserts, "a failed run writes no snapshot")
	require.Len(t, writer.statuses, 1)
	assert.Equal(t, statusUpdate{Slug: "santos_terminal", Status: "DEGRADED", Score: "0.8333333333333333"}, writer.statuses[0],
		"HEALTHY -> DEGRADED with the evaluated-check score")
}

// TestConnectorRunMalformedOutputsDegrade walks the hard checks: each
// broken output fails one check, degrades the connector and writes
// nothing.
func TestConnectorRunMalformedOutputsDegrade(t *testing.T) {
	cases := map[string]func(out *aiengine.ConnectorOutput){
		"bad schema_version": func(o *aiengine.ConnectorOutput) { o.SchemaVersion = "2" },
		"empty kind":         func(o *aiengine.ConnectorOutput) { o.Kind = "  " },
		"empty rates":        func(o *aiengine.ConnectorOutput) { o.Rates = json.RawMessage(`[]`) },
		"rates not array":    func(o *aiengine.ConnectorOutput) { o.Rates = json.RawMessage(`{"a":1}`) },
		"bad currency": func(o *aiengine.ConnectorOutput) {
			o.Rates = json.RawMessage(`[{"location":"BRSSZ","cif_min":"0","cif_max":"1","period_days":7,"amount":"1","currency":"USDD"}]`)
		},
		"amount as number": func(o *aiengine.ConnectorOutput) {
			o.Rates = json.RawMessage(`[{"location":"BRSSZ","cif_min":"0","cif_max":"1","period_days":7,"amount":150,"currency":"USD"}]`)
		},
		"inverted cif range": func(o *aiengine.ConnectorOutput) {
			o.Rates = json.RawMessage(`[{"location":"BRSSZ","cif_min":"9","cif_max":"1","period_days":7,"amount":"1","currency":"USD"}]`)
		},
		"slug mismatch":  func(o *aiengine.ConnectorOutput) { o.ConnectorSlug = "other_connector" },
		"bad fetched_at": func(o *aiengine.ConnectorOutput) { o.FetchedAt = "not a timestamp" },
		"bad base64":     func(o *aiengine.ConnectorOutput) { o.RawContent = "!!!" },
		"missing parser": func(o *aiengine.ConnectorOutput) { o.ParserVersion = "" },
	}
	for name, mutate := range cases {
		out := connectorOutput(t, connectorRaw)
		mutate(out)
		w, _, writer, _, store := newRunRig("HEALTHY", out, nil)

		err := w.Work(context.Background(), runJob())
		require.NoError(t, err, "%s: a failed-check run commits its decision", name)
		assert.Empty(t, store.Keys(), "%s writes no object", name)
		assert.Empty(t, writer.inserts, "%s writes no snapshot", name)
		require.Len(t, writer.statuses, 1, "%s must degrade", name)
		assert.Equal(t, "DEGRADED", writer.statuses[0].Status, name)
	}
}

// TestConnectorRunEngineErrorRetries: a transport fault is a retry, never
// a verdict on the connector — the run's error propagates for River and
// no status moves (issue #102: a degraded connector needs drift
// evidence, not silence).
func TestConnectorRunEngineErrorRetries(t *testing.T) {
	w, _, writer, txs, _ := newRunRig("HEALTHY", nil, errors.New("connection refused"))

	err := w.Work(context.Background(), runJob())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "santos_terminal")
	assert.Empty(t, writer.statuses, "a transient failure moves no status")
	assert.Zero(t, txs.txCalls, "no tx opened")
}

// TestConnectorRunEngine404Retries: the engine's route may not be
// deployed yet — a non-transient status is still just an engine error
// the worker returns for retry, never a degrade.
func TestConnectorRunEngine404Retries(t *testing.T) {
	w, _, writer, _, _ := newRunRig("HEALTHY", nil,
		&aiengine.EngineError{Op: "connector_run", StatusCode: 404, Detail: "unknown route"})
	err := w.Work(context.Background(), runJob())
	require.Error(t, err)
	assert.Empty(t, writer.statuses)
}

// TestConnectorRunContractViolationDegrades: a body that cannot decode
// into the contract IS drift evidence — output_schema fails and the
// connector degrades.
func TestConnectorRunContractViolationDegrades(t *testing.T) {
	w, _, writer, _, _ := newRunRig("HEALTHY", nil,
		&aiengine.EngineError{Op: "connector_run", Contract: true, Detail: "invalid character"})

	require.NoError(t, w.Work(context.Background(), runJob()))
	require.Len(t, writer.statuses, 1)
	assert.Equal(t, "DEGRADED", writer.statuses[0].Status)
}

// TestConnectorRunUnconfiguredRetries: the fail-soft binding's refusal is
// a deploy gap — it carries Contract=true, so the worker must check the
// Unconfigured marker before treating it as drift (issue #102 step 2).
func TestConnectorRunUnconfiguredRetries(t *testing.T) {
	_, unconfErr := aiengine.UnconfiguredClient{}.RunConnector(context.Background(), "x")
	w, _, writer, _, _ := newRunRig("HEALTHY", nil, unconfErr)

	err := w.Work(context.Background(), runJob())
	require.Error(t, err, "the unconfigured refusal retries like a missing route")
	assert.Empty(t, writer.statuses, "a deploy gap is not connector drift")
}

// TestConnectorRunHealingCloses: a passing run on a HEALING connector
// walks the single legal edge back to HEALTHY.
func TestConnectorRunHealingCloses(t *testing.T) {
	w, _, writer, _, _ := newRunRig("HEALING", connectorOutput(t, connectorRaw), nil)
	require.NoError(t, w.Work(context.Background(), runJob()))
	require.Len(t, writer.statuses, 1)
	assert.Equal(t, statusUpdate{Slug: "santos_terminal", Status: "HEALTHY", Score: "1"}, writer.statuses[0])
}

// TestConnectorRunDegradedWalksBack: a passing run IS the repaired-parser
// evidence — a DEGRADED connector walks DEGRADED -> HEALING -> HEALTHY
// through the provisioned edges, in the same tx as its snapshot.
func TestConnectorRunDegradedWalksBack(t *testing.T) {
	w, _, writer, _, _ := newRunRig("DEGRADED", connectorOutput(t, connectorRaw), nil)
	require.NoError(t, w.Work(context.Background(), runJob()))
	require.Len(t, writer.statuses, 2)
	assert.Equal(t, "HEALING", writer.statuses[0].Status)
	assert.Equal(t, "HEALTHY", writer.statuses[1].Status)
	assert.Len(t, writer.inserts, 1, "the snapshot lands in the same tx")
}

// TestConnectorRunDegradedStaysOnFailure: a failing run on an
// already-DEGRADED connector has no legal edge to take — the refused
// DEGRADED -> DEGRADED call must never reach the function; the run logs
// its checks and leaves the status for the healing loop.
func TestConnectorRunDegradedStaysOnFailure(t *testing.T) {
	out := connectorOutput(t, connectorRaw)
	out.SourceContentHash = "0000000000000000000000000000000000000000000000000000000000000000"
	w, _, writer, _, _ := newRunRig("DEGRADED", out, nil)

	require.NoError(t, w.Work(context.Background(), runJob()))
	assert.Empty(t, writer.statuses, "no legal edge out of a failing DEGRADED run")
	assert.Empty(t, writer.inserts)
}

// TestConnectorRunMissingConnector: the registry row vanished between
// enqueue and run — nothing to do, no engine call, no error.
func TestConnectorRunMissingConnector(t *testing.T) {
	cat := &fakeConnectorCatalog{found: false}
	runner := &fakeConnectorRunner{}
	w := jobs.NewConnectorRunWorker(cat, &fakeConnectorPlatform{writer: &fakeConnectorWriter{}}, runner, platform.NewFakeStorage(), workerClock)

	require.NoError(t, w.Work(context.Background(), runJob()))
	assert.Zero(t, runner.calls)
}

// TestConnectorRunFutureFetchedAtClamps: scraped_at is the connector's
// fetched_at — unless it claims the future, in which case the worker
// clock wins (an engine must not game the freshness window, rule 6).
func TestConnectorRunFutureFetchedAtClamps(t *testing.T) {
	out := connectorOutput(t, connectorRaw)
	out.FetchedAt = "2030-01-01T00:00:00Z"
	w, _, writer, _, _ := newRunRig("HEALTHY", out, nil)

	require.NoError(t, w.Work(context.Background(), runJob()))
	require.Len(t, writer.inserts, 1)
	assert.Equal(t, workerClock(), writer.inserts[0].ScrapedAt)
}

// mustJSON re-encodes a decoded value for JSONEq assertions.
func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	return string(raw)
}
