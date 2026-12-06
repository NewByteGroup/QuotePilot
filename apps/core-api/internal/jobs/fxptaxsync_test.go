package jobs

// Unit tests for the fx_ptax_sync worker and its São Paulo wall-clock
// schedule. The worker test uses a recording syncer; idempotent database
// upserts are already covered by internal/fx's real-Postgres tests.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingPTAXSyncer struct {
	currencies []string
	since      time.Time
	until      time.Time
	err        error
}

func (s *recordingPTAXSyncer) EnsurePTAX(_ context.Context, currencies []string, since, until time.Time) error {
	s.currencies = append([]string{}, currencies...)
	s.since = since
	s.until = until
	return s.err
}

func TestFXPTAXSyncWindowUsesSaoPauloDate(t *testing.T) {
	// 2026-03-11 01:00 UTC is still 2026-03-10 in São Paulo (UTC-3). The
	// window ends on that São Paulo calendar date, never on UTC's date.
	now := time.Date(2026, 3, 11, 1, 0, 0, 0, time.UTC)
	syncer := &recordingPTAXSyncer{}
	worker, err := NewFXPTAXSyncWorker(syncer, func() time.Time { return now })
	require.NoError(t, err)

	require.NoError(t, worker.Work(context.Background(), &river.Job[FXPTAXSyncArgs]{}))
	assert.Equal(t, []string{"EUR", "USD"}, syncer.currencies)
	assert.Equal(t, time.Date(2026, 2, 24, 0, 0, 0, 0, time.UTC), syncer.since,
		"the 14-day lookback reaches the engine's inclusive canonical boundary")
	assert.Equal(t, time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC), syncer.until)
}

func TestFXPTAXSyncErrorPropagatesForRetry(t *testing.T) {
	want := errors.New("fetch failed")
	syncer := &recordingPTAXSyncer{err: want}
	worker, err := NewFXPTAXSyncWorker(syncer, time.Now)
	require.NoError(t, err)

	err = worker.Work(context.Background(), &river.Job[FXPTAXSyncArgs]{})
	require.ErrorIs(t, err, want, "fetch/upsert failures are River-retryable")
}

func TestFXPTAXSyncRequiresSyncer(t *testing.T) {
	worker, err := NewFXPTAXSyncWorker(nil, time.Now)
	require.NoError(t, err)
	require.Error(t, worker.Work(context.Background(), &river.Job[FXPTAXSyncArgs]{}))
}

func TestSaoPauloDateProjectsOntoLocalCalendar(t *testing.T) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	require.NoError(t, err)

	// 02:59 UTC on the 11th is 23:59 on the 10th in São Paulo (UTC-3).
	late := time.Date(2026, 3, 11, 2, 59, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC), saoPauloDate(late, loc))

	// 03:00 UTC is exactly São Paulo midnight: the date rolls over.
	rollover := time.Date(2026, 3, 11, 3, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 3, 11, 0, 0, 0, 0, time.UTC), saoPauloDate(rollover, loc))
}

func TestSaoPaulo0615Schedule(t *testing.T) {
	schedule, err := NewSaoPaulo0615Schedule()
	require.NoError(t, err)

	before := time.Date(2026, 3, 10, 8, 0, 0, 0, time.UTC) // 05:00 in São Paulo
	assert.Equal(t, time.Date(2026, 3, 10, 9, 15, 0, 0, time.UTC), schedule.Next(before),
		"same São Paulo day at 06:15, returned as the equivalent UTC instant")

	exactly := time.Date(2026, 3, 10, 9, 15, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 3, 11, 9, 15, 0, 0, time.UTC), schedule.Next(exactly),
		"strictly after current — the exact tick schedules tomorrow, never a zero-duration loop")

	after := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, time.Date(2026, 3, 11, 9, 15, 0, 0, time.UTC), schedule.Next(after))
}
