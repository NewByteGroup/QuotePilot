package main

// Unit tests for the run() wiring seams the S1 slice added: the
// enqueueIngest adapter, the receiver binding and the storage binding.
// enqueue_test.go proves the auth adapter's transaction contract end to
// end on real Postgres; these pin the S1 pieces at the seam — a fake
// JobInserter suffices because InsertTx itself is proven there and in
// inbox's webhook-chain test.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/carrier"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/resend"
)

// spyInserter records what InsertTx was asked to stage; fail makes the
// insert error so the adapter's wrap is observable.
type spyInserter struct {
	calls int
	args  river.JobArgs
	fail  error
}

func (s *spyInserter) InsertTx(_ context.Context, _ pgx.Tx, args river.JobArgs, _ *river.InsertOpts) (*rivertype.JobInsertResult, error) {
	s.calls++
	s.args = args
	return nil, s.fail
}

// TestEnqueueIngestStagesJob pins the adapter contract: the webhook's three
// ids land in an IngestArgs — queue and uniqueness come from its
// InsertOpts, so the adapter passes no explicit opts.
func TestEnqueueIngestStagesJob(t *testing.T) {
	sp := &spyInserter{}
	org, corr, msg := uuid.New(), uuid.New(), uuid.New()
	require.NoError(t, enqueueIngest(sp)(context.Background(), nil, org, corr, msg))
	require.Equal(t, 1, sp.calls)
	got, ok := sp.args.(jobs.IngestArgs)
	require.True(t, ok, "the adapter must stage IngestArgs, got %T", sp.args)
	assert.Equal(t, org, got.OrganizationID)
	assert.Equal(t, corr, got.CorrelationID)
	assert.Equal(t, msg, got.InboundMessageID)
}

// TestEnqueueIngestErrorWraps proves the adapter names the failed staging:
// "server: enqueue rfq_ingest <id>: …" so the webhook's 500 log can name
// the receipt whose job was stranded by the rollback.
func TestEnqueueIngestErrorWraps(t *testing.T) {
	msg := uuid.New()
	sp := &spyInserter{fail: errors.New("insert refused")}
	err := enqueueIngest(sp)(context.Background(), nil, uuid.New(), uuid.New(), msg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "enqueue rfq_ingest")
	assert.Contains(t, err.Error(), msg.String())
}

func TestNewExtractWorkerDevReferenceGate(t *testing.T) {
	for _, allow := range []bool{false, true} {
		assert.Equal(t, allow, newExtractWorker(nil, nil, nil, allow).AllowDevReferences)
	}
}

// TestNewReceiver pins the two receiver bindings: the real ReceivingClient
// only when RESEND_API_KEY exists, else the unconfigured stub that fails
// loudly (permanent) instead of silently disabling ingest.
func TestNewReceiver(t *testing.T) {
	require.IsType(t, &resend.ReceivingClient{}, newReceiver(&platform.Config{ResendAPIKey: "re_x"}))
	require.IsType(t, resend.UnconfiguredReceiver{}, newReceiver(&platform.Config{}))
}

// TestNewStorage pins the dev-storage binding: with no S3 envs at all,
// DirStorage at QP_STORAGE_DIR when set, the repo-local .dev-storage
// default otherwise — bytes survive a restart, which the in-memory fake
// could not promise.
func TestNewStorage(t *testing.T) {
	for _, name := range []string{
		"QP_STORAGE_S3_ENDPOINT", "QP_STORAGE_BUCKET",
		"QP_STORAGE_ACCESS_KEY_ID", "QP_STORAGE_SECRET_ACCESS_KEY",
		"QP_STORAGE_S3_REGION",
	} {
		t.Setenv(name, "")
	}

	want := t.TempDir() + "/nested"
	t.Setenv("QP_STORAGE_DIR", want)
	s := newStorage()
	dir, ok := s.(*platform.DirStorage)
	require.True(t, ok, "newStorage must bind DirStorage, got %T", s)
	assert.Equal(t, want, dir.Root())

	t.Setenv("QP_STORAGE_DIR", "")
	s = newStorage()
	dir, ok = s.(*platform.DirStorage)
	require.True(t, ok)
	assert.Equal(t, ".dev-storage", dir.Root())
}

// TestNewStorageS3 pins the R2 selection: all four credential envs bind
// S3Storage with the env-supplied endpoint/bucket and R2's "auto" region
// default; a partial set is a misconfiguration — the store falls back to
// DirStorage instead of dying on the first signed request.
func TestNewStorageS3(t *testing.T) {
	t.Setenv("QP_STORAGE_S3_ENDPOINT", "https://acct.r2.cloudflarestorage.com")
	t.Setenv("QP_STORAGE_BUCKET", "quotepilot-dev")
	t.Setenv("QP_STORAGE_ACCESS_KEY_ID", "key")
	t.Setenv("QP_STORAGE_SECRET_ACCESS_KEY", "secret")
	t.Setenv("QP_STORAGE_S3_REGION", "")

	s := newStorage()
	s3, ok := s.(*platform.S3Storage)
	require.True(t, ok, "full S3 envs must bind S3Storage, got %T", s)
	assert.Equal(t, "https://acct.r2.cloudflarestorage.com", s3.Endpoint())
	assert.Equal(t, "quotepilot-dev", s3.Bucket())
	assert.Equal(t, "auto", s3.Region(), "R2 signs region 'auto'")

	t.Setenv("QP_STORAGE_S3_REGION", "weur")
	assert.Equal(t, "weur", newStorage().(*platform.S3Storage).Region())

	t.Setenv("QP_STORAGE_SECRET_ACCESS_KEY", "")
	s = newStorage()
	_, ok = s.(*platform.DirStorage)
	require.True(t, ok, "a partial S3 env set must fall back to DirStorage, got %T", s)
}

// TestReprocessMinInterval pins the env contract (spec Reprocess): whole
// seconds honored, unset/unreadable/non-positive degrades to the spec's
// 60 s floor — a broken value must not disable the per-RFQ gate.
func TestReprocessMinInterval(t *testing.T) {
	t.Setenv("REPROCESS_MIN_INTERVAL", "")
	require.Equal(t, reprocessDefaultInterval, reprocessMinInterval())
	t.Setenv("REPROCESS_MIN_INTERVAL", "90")
	require.Equal(t, 90*time.Second, reprocessMinInterval())
	t.Setenv("REPROCESS_MIN_INTERVAL", "abc")
	require.Equal(t, reprocessDefaultInterval, reprocessMinInterval())
	t.Setenv("REPROCESS_MIN_INTERVAL", "0")
	require.Equal(t, reprocessDefaultInterval, reprocessMinInterval(),
		"a zero floor would let retry loops fan out carrier calls")
}

// TestNewRateFetcher pins the S3a binding decision (spec S3a): the
// mirror wins only on its explicit opt-in (the production guard lives in
// config.validate), the LIVE ai-engine binding otherwise — with the
// fail-soft unconfigured stub when AI_ENGINE_URL is absent.
func TestNewRateFetcher(t *testing.T) {
	t.Setenv("MIRROR_PORTAL_ENABLED", "true")
	require.IsType(t, carrier.MirrorFetcher{}, newRateFetcher(&platform.Config{AIEngineURL: "http://engine"}),
		"the opt-in mirror wins even with a live URL configured")

	t.Setenv("MIRROR_PORTAL_ENABLED", "")
	live := newRateFetcher(&platform.Config{AIEngineURL: "http://engine", AIEngineToken: "tok"})
	require.IsType(t, &carrier.LiveFetcher{}, live)
	assert.Equal(t, "CMA_CGM", live.Carrier())
	assert.Equal(t, carrier.SourceLive, live.Source())

	stub := newRateFetcher(&platform.Config{})
	require.IsType(t, &carrier.LiveFetcher{}, stub,
		"the unconfigured binding is still the LIVE fetcher shape — its calls fail loudly")
}
