package jobs

// connectorrun.go — connector.run (RFC-003 §3-§4, issue #102): the
// platform-side half of the public-snapshot pipeline. One attempt:
//
//  1. load the connectors row through qp_app (Layer C is SELECT-only —
//     platform-global, no RLS, no tenant context anywhere);
//  2. call ai-engine's /connectors/<slug>/run — transport faults and
//     statuses like 404 alike are plain retries while the engine-side
//     route may not be deployed yet; only a contract-violating body is
//     connector drift (the output_schema hard check fails);
//  3. verify sha256(decoded raw_content) == source_content_hash;
//  4. run the v1 S_conf hard checks (required fields, schema_version,
//     kind, rates non-empty, per-row domains — the same parseRateRow
//     rules the snapshot decoder applies at read time); the §4 soft
//     checks stay unconfigured placeholders marked not_evaluated;
//  5. on pass: put the raw bytes under connectors/<slug>/<hash>.md and
//     write the immutable public_snapshots row plus the connector's
//     return to HEALTHY — inside one qp_admin tx through the provisioned
//     functions (never a raw INSERT: the immutability trigger refuses);
//  6. on any hard fail: platform_update_connector_status -> DEGRADED
//     and the check results logged — no snapshot is written.
//
// Args carry the connector id only (AGENTS.md rule 7); the job rides the
// default queue with platform maintenance (auth_mail_sweep precedent)
// and dedupes per connector per schedule window.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// ConnectorScheduleInterval is the fan-out cadence the periodic
// connector.schedule job and connector.run's per-window dedupe share —
// at most one run per connector lands per window (issue #102).
const ConnectorScheduleInterval = 6 * time.Hour

// connectorRunTimeout bounds one attempt: the bounded engine call
// (aiengine's httpTimeout) plus the storage put and the admin tx.
const connectorRunTimeout = 120 * time.Second

// maxConnectorContentBytes caps the decoded raw_content the platform
// stores (contract: 1 MiB). An oversize source fails the hard check —
// the connector must fail, never truncate (RFC-003 §3).
const maxConnectorContentBytes = 1 << 20

// Connector status vocabulary — app.connector_status (migration 0002).
const (
	connectorHealthy  = "HEALTHY"
	connectorDegraded = "DEGRADED"
	connectorHealing  = "HEALING"
)

// ConnectorRunArgs carries the registry row id only (AGENTS.md rule 7).
type ConnectorRunArgs struct {
	ConnectorID uuid.UUID `json:"connector_id" river:"unique"`
}

// Kind returns the River job kind.
func (ConnectorRunArgs) Kind() string { return "connector.run" }

// InsertOpts routes the job to the default queue — platform maintenance
// like auth_mail_sweep — and dedupes per connector per schedule window:
// ByPeriod buckets the insert time to ConnectorScheduleInterval so a
// backlog of schedule ticks or a retrying fan-out can never pile several
// runs of the same connector into one window.
func (ConnectorRunArgs) InsertOpts() river.InsertOpts {
	opts := entityUnique(river.QueueDefault)
	opts.UniqueOpts.ByPeriod = ConnectorScheduleInterval
	return opts
}

// ConnectorRow is the registry slice the worker reads through qp_app.
type ConnectorRow struct {
	ID        uuid.UUID
	Slug      string
	Status    string
	TargetURL string
}

// ConnectorCatalog is the Layer C read seam (qp_app pool — SELECT only,
// platform-global, no RLS). Tests bind a named fake.
type ConnectorCatalog interface {
	// Connector loads one registry row by id; found=false is a miss,
	// never an error.
	Connector(ctx context.Context, id uuid.UUID) (ConnectorRow, bool, error)
	// RunnableConnectors lists the scheduler's fan-out set: HEALTHY,
	// DEGRADED and HEALING — every status the provisioned functions can
	// still move.
	RunnableConnectors(ctx context.Context) ([]ConnectorRow, error)
}

// ConnectorRunner is the narrow ai-engine slice the worker consumes
// (carrier.Searcher precedent): *aiengine.HTTPClient and
// aiengine.UnconfiguredClient satisfy it, tests bind a named fake.
type ConnectorRunner interface {
	RunConnector(ctx context.Context, slug string) (*aiengine.ConnectorOutput, error)
}

// ConnectorPlatform is the qp_admin write path: every call to fn runs
// inside one transaction so the snapshot row and the status walk commit
// or roll back together. Tests bind a named fake whose InConnectorTx
// invokes fn with itself.
type ConnectorPlatform interface {
	InConnectorTx(ctx context.Context, fn func(ctx context.Context, w ConnectorWriter) error) error
}

// ConnectorWriter is the provisioned app.platform_* surface inside the
// tx — the ONLY path into public_snapshots and connectors.status (the
// immutability trigger refuses direct writes for every role).
type ConnectorWriter interface {
	InsertPublicSnapshot(ctx context.Context, p PublicSnapshotInsert) (uuid.UUID, error)
	UpdateConnectorStatus(ctx context.Context, slug, status string, score decimal.Decimal) error
}

// PublicSnapshotInsert mirrors platform_insert_public_snapshot's params
// (migration 0002) — extracted rates and check results are the raw jsonb
// blobs the worker already encoded.
type PublicSnapshotInsert struct {
	ConnectorSlug   string
	ParserVersion   string
	SourceURL       string
	RawMarkdownHash string
	StorageKey      string
	ExtractedRates  []byte
	ConfidenceScore decimal.Decimal
	CheckResults    []byte
	ScrapedAt       time.Time
}

// ConnectorRunWorker is connector.run (file header): validate the
// connector's output deterministically, then either publish the
// immutable snapshot or mark the connector DEGRADED.
type ConnectorRunWorker struct {
	river.WorkerDefaults[ConnectorRunArgs]
	// Connectors is the qp_app Layer C read seam.
	Connectors ConnectorCatalog
	// Platform is the qp_admin provisioned-function seam.
	Platform ConnectorPlatform
	// Engine is the ai-engine seam (HTTPClient in prod, named fake in
	// tests).
	Engine ConnectorRunner
	// Storage receives the raw content under the platform prefix.
	Storage platform.ObjectStorage
	// clock is injected so tests pin scraped_at's future clamp.
	clock func() time.Time
}

// NewConnectorRunWorker builds the worker.
//
//	w := jobs.NewConnectorRunWorker(jobs.NewConnectorCatalog(db.Pool()),
//		jobs.NewConnectorPlatform(admin.Pool()), engine, storage, time.Now)
func NewConnectorRunWorker(cat ConnectorCatalog, platform ConnectorPlatform, engine ConnectorRunner, store platform.ObjectStorage, clock func() time.Time) *ConnectorRunWorker {
	return &ConnectorRunWorker{Connectors: cat, Platform: platform, Engine: engine, Storage: store, clock: clock}
}

// Timeout bounds one attempt (documented on the constant).
func (w *ConnectorRunWorker) Timeout(*river.Job[ConnectorRunArgs]) time.Duration {
	return connectorRunTimeout
}

// Work runs one connector pass: load → engine call → verify → publish or
// degrade. Transient faults propagate for River's retry; a passing or
// failed-check outcome commits its decision and returns nil.
func (w *ConnectorRunWorker) Work(ctx context.Context, job *river.Job[ConnectorRunArgs]) error {
	if w.Connectors == nil || w.Platform == nil || w.Engine == nil || w.Storage == nil {
		return errors.New("jobs: connector_run: worker not configured")
	}
	conn, found, err := w.Connectors.Connector(ctx, job.Args.ConnectorID)
	if err != nil {
		return fmt.Errorf("jobs: connector_run: load connector %s: %w", job.Args.ConnectorID, err)
	}
	if !found {
		return nil // registry row gone — nothing to run
	}
	out, err := w.Engine.RunConnector(ctx, conn.Slug)
	if err != nil {
		return w.engineFailure(ctx, conn, err)
	}
	if out == nil {
		return w.degrade(ctx, conn, failedOutputChecks("engine returned a nil output"))
	}
	raw, checks := evaluateConnectorOutput(conn, out)
	if hardFailed(checks) {
		return w.degrade(ctx, conn, checks)
	}
	return w.publish(ctx, conn, out, raw, checks)
}

// engineFailure classifies a failed engine call. A contract-violating
// body is connector drift — the output_schema hard check fails and the
// connector degrades. Everything else is an ordinary retry: transport
// faults, the unconfigured sentinel, and non-transient statuses like 404
// while the engine-side route may not be deployed yet — a connector's
// health must never be judged by an engine that did not answer (issue
// #102 step 2).
func (w *ConnectorRunWorker) engineFailure(ctx context.Context, conn ConnectorRow, err error) error {
	if aiengine.IsContractViolation(err) && !aiengine.IsUnconfigured(err) {
		return w.degrade(ctx, conn, failedOutputChecks(truncate(
			"engine output did not decode: "+err.Error(), maxCheckDetail)))
	}
	return fmt.Errorf("jobs: connector_run: engine %s: %w", conn.Slug, err)
}

// publish is the success path: raw bytes under the platform prefix, then
// the immutable snapshot row and the connector's return to HEALTHY —
// inside one qp_admin tx so the two never split (issue #102 step 5).
func (w *ConnectorRunWorker) publish(ctx context.Context, conn ConnectorRow, out *aiengine.ConnectorOutput, raw []byte, checks []connectorCheck) error {
	key := connectorContentKey(conn.Slug, out.SourceContentHash)
	if err := w.Storage.Put(ctx, key, raw); err != nil {
		return fmt.Errorf("jobs: connector_run: storage put %q: %w", key, err)
	}
	rates, err := snapshotEnvelope(out)
	if err != nil {
		return fmt.Errorf("jobs: connector_run: envelope %s: %w", conn.Slug, err)
	}
	results, err := json.Marshal(checks)
	if err != nil {
		return fmt.Errorf("jobs: connector_run: check results %s: %w", conn.Slug, err)
	}
	scrapedAt, err := scrapedTimestamp(out, w.clock())
	if err != nil {
		return fmt.Errorf("jobs: connector_run: scraped_at %s: %w", conn.Slug, err)
	}
	insert := PublicSnapshotInsert{
		ConnectorSlug:   conn.Slug,
		ParserVersion:   out.ParserVersion,
		SourceURL:       out.SourceURL,
		RawMarkdownHash: strings.ToLower(strings.TrimSpace(out.SourceContentHash)),
		StorageKey:      key,
		ExtractedRates:  rates,
		ConfidenceScore: connectorScore(checks),
		CheckResults:    results,
		ScrapedAt:       scrapedAt,
	}
	return w.Platform.InConnectorTx(ctx, func(ctx context.Context, pw ConnectorWriter) error {
		id, err := pw.InsertPublicSnapshot(ctx, insert)
		if err != nil {
			return fmt.Errorf("jobs: connector_run: insert snapshot %s: %w", conn.Slug, err)
		}
		if err := markHealthy(ctx, pw, conn, insert.ConfidenceScore); err != nil {
			return fmt.Errorf("jobs: connector_run: status %s: %w", conn.Slug, err)
		}
		slog.InfoContext(ctx, "jobs: connector_run: snapshot published",
			"connector", conn.Slug, "snapshot_id", id.String(), "score", insert.ConfidenceScore.String())
		return nil
	})
}

// degrade marks the connector DEGRADED with the computed score and logs
// the failing checks. The failing check_results_json has no provisioned
// column outside a snapshot row — platform_update_connector_status takes
// no payload — so the log carries it until the healing path owns the
// evidence (issue #102 step 6; RFC-003 §6 session wiring is a later
// phase). A connector already DEGRADED or mid-HEALING cannot take the
// edge — the provisioned function refuses it — so the run only logs and
// leaves the status for the healing loop to move.
func (w *ConnectorRunWorker) degrade(ctx context.Context, conn ConnectorRow, checks []connectorCheck) error {
	score := connectorScore(checks)
	results, _ := json.Marshal(checks)
	slog.WarnContext(ctx, "jobs: connector_run: hard checks failed",
		"connector", conn.Slug, "status", conn.Status,
		"score", score.String(), "check_results", string(results))
	if conn.Status != connectorHealthy {
		return nil
	}
	return w.Platform.InConnectorTx(ctx, func(ctx context.Context, pw ConnectorWriter) error {
		return pw.UpdateConnectorStatus(ctx, conn.Slug, connectorDegraded, score)
	})
}

// markHealthy moves the connector to HEALTHY through the provisioned
// transitions only (migration 0002 permits the HEALTHY -> DEGRADED ->
// HEALING -> HEALTHY cycle): already-HEALTHY needs no call (the same-
// status edge is refused), a healing connector closes in one step, and a
// degraded connector walks the two-step path — a passing run IS the
// repaired-parser evidence RFC-003 §6.3 waits for, so phases 1-2 let it
// recover here.
func markHealthy(ctx context.Context, w ConnectorWriter, conn ConnectorRow, score decimal.Decimal) error {
	switch conn.Status {
	case connectorHealthy:
		return nil
	case connectorHealing:
		return w.UpdateConnectorStatus(ctx, conn.Slug, connectorHealthy, score)
	case connectorDegraded:
		if err := w.UpdateConnectorStatus(ctx, conn.Slug, connectorHealing, score); err != nil {
			return err
		}
		return w.UpdateConnectorStatus(ctx, conn.Slug, connectorHealthy, score)
	default:
		return fmt.Errorf("unknown connector status %q", conn.Status)
	}
}

// snapshotEnvelope wraps the connector's envelope fields verbatim — the
// rates bytes pass through unmodified so the persisted
// extracted_rates_json is exactly what the connector emitted (issue
// #102; unknown row keys stay for forward compatibility).
func snapshotEnvelope(out *aiengine.ConnectorOutput) ([]byte, error) {
	return json.Marshal(struct {
		SchemaVersion string          `json:"schema_version"`
		Kind          string          `json:"kind"`
		Rates         json.RawMessage `json:"rates"`
	}{out.SchemaVersion, out.Kind, out.Rates})
}

// connectorContentKey is the platform-prefix object key (RFC-003 §3):
// content-addressed, so a retried run's same-hash Put overwrites
// harmlessly and distinct fetches never collide.
func connectorContentKey(slug, hash string) string {
	return "connectors/" + slug + "/" + strings.ToLower(strings.TrimSpace(hash)) + ".md"
}

// scrapedTimestamp is the snapshot's scraped_at: the connector's
// fetched_at clamped to the worker clock — an engine must not claim a
// future fetch to game the freshness window (rule 6).
func scrapedTimestamp(out *aiengine.ConnectorOutput, now time.Time) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, out.FetchedAt)
	if err != nil {
		return time.Time{}, fmt.Errorf("fetched_at %q: %w", out.FetchedAt, err)
	}
	if t.After(now) {
		return now, nil
	}
	return t, nil
}
