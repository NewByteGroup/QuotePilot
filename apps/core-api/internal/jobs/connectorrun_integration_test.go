package jobs_test

// Real-Postgres tests for connector.run's platform write path (issue
// #102): the qp_app catalog read, the qp_admin platform_* writes inside
// one tx, the one-way status walk and the immutability trigger that
// makes the function the only write path. The engine is the named fake —
// nothing here needs a live ai-engine.
//
// Skips under -short or without POSTGRES_DSN/QP_ADMIN_DSN/MIGRATOR_DSN;
// seeds go through qp_migrator (Layer C is SELECT-only for qp_app) and
// the snapshot rows the runs write are immutable — they accumulate
// across runs by design, so every assertion is scoped to its own
// freshly seeded connector.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// integrationOutput is connectorOutput with the seeded slug and a live
// timestamp — the real flow must satisfy the same contract.
func integrationOutput(t *testing.T, slug, raw string) *aiengine.ConnectorOutput {
	t.Helper()
	sum := sha256.Sum256([]byte(raw))
	return &aiengine.ConnectorOutput{
		ConnectorSlug:     slug,
		ParserVersion:     "int-1.0",
		SourceURL:         "https://example.com/rates",
		FetchedAt:         time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
		SourceContentHash: hex.EncodeToString(sum[:]),
		RawContent:        base64.StdEncoding.EncodeToString([]byte(raw)),
		SchemaVersion:     "1",
		Kind:              "terminal_storage_bands",
		Rates: json.RawMessage(
			`[{"location":"BRSSZ","cif_min":"0","cif_max":"1000","period_days":7,"amount":"150.00","currency":"USD"}]`),
	}
}

// runWorker wires the worker to the real pools — qp_app for the catalog
// read, qp_admin for the platform writes — with the fake engine and
// FakeStorage.
func runWorker(t *testing.T, cat jobs.ConnectorCatalog, adminPool *pgxpool.Pool, runner *fakeConnectorRunner, store *platform.FakeStorage) *jobs.ConnectorRunWorker {
	t.Helper()
	return jobs.NewConnectorRunWorker(
		cat, jobs.NewConnectorPlatform(adminPool), runner, store, time.Now)
}

// TestConnectorRunPublishesSnapshot is the end-to-end happy path: a
// HEALTHY connector's valid output becomes one immutable public_snapshots
// row through platform_insert_public_snapshot — plus last_scraped_at —
// with no status write (HEALTHY -> HEALTHY is refused).
func TestConnectorRunPublishesSnapshot(t *testing.T) {
	db := testenv.Open(t)
	admin := testenv.AdminDB(t)
	migrator := testenv.MigratorPool(t)
	ctx := context.Background()

	id, slug := seedConnector(t, migrator, "HEALTHY")
	out := integrationOutput(t, slug, "# rates for "+slug)
	runner := &fakeConnectorRunner{out: out}
	store := platform.NewFakeStorage()
	w := runWorker(t, jobs.NewConnectorCatalog(db.Pool()), admin.Pool(), runner, store)

	require.NoError(t, w.Work(ctx, &river.Job[jobs.ConnectorRunArgs]{
		Args: jobs.ConnectorRunArgs{ConnectorID: id},
	}))

	// qp_app holds SELECT on Layer C — read the row the function wrote.
	var hash, storageKey, parser string
	var rates, checks []byte
	var score float64
	var scrapedAt time.Time
	require.NoError(t, db.Pool().QueryRow(ctx, `
		SELECT raw_markdown_hash, storage_key, parser_version,
		       extracted_rates_json::text, check_results_json::text,
		       confidence_score, scraped_at
		FROM app.public_snapshots WHERE connector_id = $1`, id).
		Scan(&hash, &storageKey, &parser, &rates, &checks, &score, &scrapedAt))
	assert.Equal(t, out.SourceContentHash, hash)
	assert.Equal(t, "connectors/"+slug+"/"+out.SourceContentHash+".md", storageKey)
	assert.Equal(t, "int-1.0", parser)
	assert.InDelta(t, 1.0, score, 0.0001, "all evaluated hard checks passed")
	var env map[string]any
	require.NoError(t, json.Unmarshal(rates, &env))
	assert.Equal(t, "1", env["schema_version"])
	assert.Equal(t, "terminal_storage_bands", env["kind"])
	assert.NotEmpty(t, checks, "check_results_json records the gate")

	// last_scraped_at moves through the same provisioned function.
	var status string
	var lastScraped *time.Time
	require.NoError(t, db.Pool().QueryRow(ctx,
		`SELECT status::text, last_scraped_at FROM app.connectors WHERE id = $1`, id).
		Scan(&status, &lastScraped))
	assert.Equal(t, "HEALTHY", status, "a healthy success asks for no status edge")
	require.NotNil(t, lastScraped)

	// The row is immutable even for qp_migrator, the table owner — qp_app
	// and qp_admin hold no UPDATE grant at all, so only the owner reaches
	// the trigger.
	var sid uuid.UUID
	require.NoError(t, db.Pool().QueryRow(ctx,
		`SELECT id FROM app.public_snapshots WHERE connector_id = $1`, id).Scan(&sid))
	_, err := migrator.Exec(ctx,
		`UPDATE app.public_snapshots SET parser_version = 'tampered' WHERE id = $1`, sid)
	require.Error(t, err, "the immutability trigger refuses UPDATE for every role")
	assert.Contains(t, err.Error(), "immutable")
}

// TestConnectorRunDegradesHealthy is the real-DB counterpart of the unit
// degrade: a hash-mismatching output moves HEALTHY -> DEGRADED through
// the provisioned function and writes no snapshot row.
func TestConnectorRunDegradesHealthy(t *testing.T) {
	db := testenv.Open(t)
	admin := testenv.AdminDB(t)
	migrator := testenv.MigratorPool(t)
	ctx := context.Background()

	id, slug := seedConnector(t, migrator, "HEALTHY")
	out := integrationOutput(t, slug, "# rates for "+slug)
	out.SourceContentHash = "0000000000000000000000000000000000000000000000000000000000000000"
	w := runWorker(t, jobs.NewConnectorCatalog(db.Pool()), admin.Pool(),
		&fakeConnectorRunner{out: out}, platform.NewFakeStorage())

	require.NoError(t, w.Work(ctx, &river.Job[jobs.ConnectorRunArgs]{
		Args: jobs.ConnectorRunArgs{ConnectorID: id},
	}))

	var status string
	var score *float64
	require.NoError(t, db.Pool().QueryRow(ctx,
		`SELECT status::text, confidence_score FROM app.connectors WHERE id = $1`, id).
		Scan(&status, &score))
	assert.Equal(t, "DEGRADED", status)
	require.NotNil(t, score, "the degrade carries the computed S_conf")
	assert.Less(t, *score, 1.0)

	var n int
	require.NoError(t, db.Pool().QueryRow(ctx,
		`SELECT count(*) FROM app.public_snapshots WHERE connector_id = $1`, id).Scan(&n))
	assert.Zero(t, n, "a failed run writes no snapshot")
}

// TestConnectorRunHealingRecoversOnPass: a passing run on a DEGRADED
// connector walks DEGRADED -> HEALING -> HEALTHY through the provisioned
// edges — the same provisioned function the healing loop will call —
// proving the status walk survives the real transition table.
func TestConnectorRunHealingRecoversOnPass(t *testing.T) {
	db := testenv.Open(t)
	admin := testenv.AdminDB(t)
	migrator := testenv.MigratorPool(t)
	ctx := context.Background()

	id, slug := seedConnector(t, migrator, "DEGRADED")
	out := integrationOutput(t, slug, "# rates for "+slug)
	w := runWorker(t, jobs.NewConnectorCatalog(db.Pool()), admin.Pool(),
		&fakeConnectorRunner{out: out}, platform.NewFakeStorage())

	require.NoError(t, w.Work(ctx, &river.Job[jobs.ConnectorRunArgs]{
		Args: jobs.ConnectorRunArgs{ConnectorID: id},
	}))

	var status string
	require.NoError(t, db.Pool().QueryRow(ctx,
		`SELECT status::text FROM app.connectors WHERE id = $1`, id).Scan(&status))
	assert.Equal(t, "HEALTHY", status,
		"a passing run is the repaired-parser evidence RFC-003 §6 waits for")
}

// TestConnectorScheduleEnqueuesJobs: the fan-out lands real
// connector.run rows in river_job through the unstarted client's
// Insert — and a second tick inside the window dedupes to zero new rows
// (ByPeriod).
func TestConnectorScheduleEnqueuesJobs(t *testing.T) {
	db := testenv.Open(t)
	migrator := testenv.MigratorPool(t)
	ctx := context.Background()

	id1, _ := seedConnector(t, migrator, "HEALTHY")
	id2, _ := seedConnector(t, migrator, "DEGRADED")

	client, err := river.NewClient(riverpgxv5.New(db.Pool()), &river.Config{Schema: "river"})
	require.NoError(t, err)
	w := jobs.NewConnectorScheduleWorker(jobs.NewConnectorCatalog(db.Pool()))
	w.Enqueuer = client

	require.NoError(t, w.Work(ctx, &river.Job[jobs.ConnectorScheduleArgs]{}))

	countRuns := func() int {
		var n int
		require.NoError(t, db.Pool().QueryRow(ctx,
			`SELECT count(*) FROM river.river_job
			 WHERE kind = 'connector.run' AND args->>'connector_id' IN ($1, $2)`,
			id1.String(), id2.String()).Scan(&n))
		return n
	}
	assert.Equal(t, 2, countRuns(), "one connector.run per runnable connector")

	// A second tick inside the same window: ByPeriod dedupe inserts
	// nothing new for these connectors.
	require.NoError(t, w.Work(ctx, &river.Job[jobs.ConnectorScheduleArgs]{}))
	assert.Equal(t, 2, countRuns(), "the window dedupe keeps the second tick from doubling")

	// river_job is qp_app-cleanable for the staged rows.
	_, err = db.Pool().Exec(ctx,
		`DELETE FROM river.river_job WHERE kind = 'connector.run' AND args->>'connector_id' IN ($1, $2)`,
		id1.String(), id2.String())
	assert.NoError(t, err)
}
