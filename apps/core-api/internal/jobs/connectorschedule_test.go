package jobs_test

// Unit tests for connector.schedule (issue #102): the fan-out lists the
// runnable registry and enqueues one connector.run per connector —
// River's unique-result flag counts as "already queued", never a
// failure.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/jobs"
)

// fakeJobEnqueuer records Insert calls and can report a configured
// unique-skip or error per position.
type fakeJobEnqueuer struct {
	args    []river.JobArgs
	skipAt  map[int]bool // index -> UniqueSkippedAsDuplicate
	failAt  map[int]error
	results int
}

func (f *fakeJobEnqueuer) Insert(_ context.Context, args river.JobArgs, _ *river.InsertOpts) (*rivertype.JobInsertResult, error) {
	i := f.results
	f.results++
	f.args = append(f.args, args)
	if err := f.failAt[i]; err != nil {
		return nil, err
	}
	return &rivertype.JobInsertResult{
		Job:                      &rivertype.JobRow{ID: int64(i + 1)},
		UniqueSkippedAsDuplicate: f.skipAt[i],
	}, nil
}

// scheduleJob is the tick the periodic insert produces.
func scheduleJob() *river.Job[jobs.ConnectorScheduleArgs] {
	return &river.Job[jobs.ConnectorScheduleArgs]{}
}

// TestConnectorScheduleFansOut: every runnable connector gets one
// connector.run carrying its id — never its slug or url (rule 7).
func TestConnectorScheduleFansOut(t *testing.T) {
	ids := []uuid.UUID{uuid.New(), uuid.New(), uuid.New()}
	cat := &fakeConnectorCatalog{runnable: []jobs.ConnectorRow{
		{ID: ids[0], Slug: "a", Status: "HEALTHY"},
		{ID: ids[1], Slug: "b", Status: "DEGRADED"},
		{ID: ids[2], Slug: "c", Status: "HEALING"},
	}}
	enq := &fakeJobEnqueuer{skipAt: map[int]bool{}, failAt: map[int]error{}}
	w := jobs.NewConnectorScheduleWorker(cat)
	w.Enqueuer = enq

	require.NoError(t, w.Work(context.Background(), scheduleJob()))

	require.Len(t, enq.args, 3)
	for i, args := range enq.args {
		run, ok := args.(jobs.ConnectorRunArgs)
		require.True(t, ok, "the enqueued kind is connector.run")
		assert.Equal(t, ids[i], run.ConnectorID)
	}
}

// TestConnectorScheduleCountsSkipped: a live connector.run already
// queued for the window answers UniqueSkippedAsDuplicate — the tick
// counts it and moves on, it is not a failure.
func TestConnectorScheduleCountsSkipped(t *testing.T) {
	cat := &fakeConnectorCatalog{runnable: []jobs.ConnectorRow{
		{ID: uuid.New(), Slug: "a", Status: "HEALTHY"},
		{ID: uuid.New(), Slug: "b", Status: "HEALTHY"},
	}}
	enq := &fakeJobEnqueuer{skipAt: map[int]bool{0: true}, failAt: map[int]error{}}
	w := jobs.NewConnectorScheduleWorker(cat)
	w.Enqueuer = enq

	require.NoError(t, w.Work(context.Background(), scheduleJob()))
	assert.Len(t, enq.args, 2, "the skip still attempted every connector")
}

// TestConnectorScheduleListError: a catalog fault propagates for retry.
func TestConnectorScheduleListError(t *testing.T) {
	w := jobs.NewConnectorScheduleWorker(&fakeConnectorCatalog{listErr: errors.New("db down")})
	w.Enqueuer = &fakeJobEnqueuer{skipAt: map[int]bool{}, failAt: map[int]error{}}
	require.Error(t, w.Work(context.Background(), scheduleJob()))
}

// TestConnectorScheduleEnqueueError: a failed insert aborts the tick —
// ByPeriod dedupe keeps the retried tick from double-running the
// connectors that already fanned out.
func TestConnectorScheduleEnqueueError(t *testing.T) {
	cat := &fakeConnectorCatalog{runnable: []jobs.ConnectorRow{
		{ID: uuid.New(), Slug: "bad_slug", Status: "HEALTHY"},
	}}
	enq := &fakeJobEnqueuer{skipAt: map[int]bool{}, failAt: map[int]error{0: errors.New("queue down")}}
	w := jobs.NewConnectorScheduleWorker(cat)
	w.Enqueuer = enq

	err := w.Work(context.Background(), scheduleJob())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad_slug", "the wrap names the connector it stranded")
}
