package jobs

// connectorschedule.go — connector.schedule (issue #102): the periodic
// fan-out. River's PeriodicJobs tick inserts one connector.schedule;
// the worker lists every runnable connector and enqueues one
// connector.run per row. Args stay empty (auth_mail_sweep precedent):
// the registry lives in app.connectors, so the job needs no payload and
// no tenant context ever crosses (AGENTS.md rule 7).
//
// Dedupe is layered: ConnectorRunArgs.ByPeriod buckets inserts into
// ConnectorScheduleInterval windows so a retried tick cannot double-run
// a connector, and entityUnique's liveJobStates means a still-live run
// wins over a new insert.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// connectorScheduleTimeout bounds one fan-out tick: the registry list
// plus an enqueue per connector.
const connectorScheduleTimeout = 60 * time.Second

// ConnectorScheduleArgs is deliberately empty: the tick reads the whole
// registry (auth_mail_sweep precedent).
type ConnectorScheduleArgs struct{}

// Kind returns the River job kind.
func (ConnectorScheduleArgs) Kind() string { return "connector.schedule" }

// InsertOpts routes the tick to the default queue and dedupes on the
// args-unique tag: with no unique fields the tag collapses to the kind,
// so one live schedule job at a time (entityUnique's liveJobStates).
func (ConnectorScheduleArgs) InsertOpts() river.InsertOpts {
	return entityUnique(river.QueueDefault)
}

// JobEnqueuer is the non-transactional slice of *river.Client the fan-out
// needs — connector.run jobs are platform work, not staged tenant work,
// so they enqueue outside any tenant tx (InsertTx's contract is for the
// rfq chain).
type JobEnqueuer interface {
	Insert(ctx context.Context, args river.JobArgs, opts *river.InsertOpts) (*rivertype.JobInsertResult, error)
}

// ConnectorScheduleWorker fans the tick out to one connector.run per
// runnable connector.
type ConnectorScheduleWorker struct {
	river.WorkerDefaults[ConnectorScheduleArgs]
	// Connectors is the qp_app Layer C read seam.
	Connectors ConnectorCatalog
	// Enqueuer is the river client — wired post-build like every
	// Inserter seam (client inserts jobs; jobs do not own the client).
	Enqueuer JobEnqueuer
}

// NewConnectorScheduleWorker builds the scheduler worker.
//
//	w := jobs.NewConnectorScheduleWorker(jobs.NewConnectorCatalog(db.Pool()))
func NewConnectorScheduleWorker(cat ConnectorCatalog) *ConnectorScheduleWorker {
	return &ConnectorScheduleWorker{Connectors: cat}
}

// Timeout bounds one tick (documented on the constant).
func (w *ConnectorScheduleWorker) Timeout(*river.Job[ConnectorScheduleArgs]) time.Duration {
	return connectorScheduleTimeout
}

// Work lists runnable connectors and enqueues connector.run for each.
// A failed enqueue aborts the tick for retry — ByPeriod dedupe keeps a
// retried tick from double-running the connectors it already fanned out
// (UniqueSkipped results are a live run already queued, not a failure).
func (w *ConnectorScheduleWorker) Work(ctx context.Context, _ *river.Job[ConnectorScheduleArgs]) error {
	if w.Connectors == nil || w.Enqueuer == nil {
		return errors.New("jobs: connector_schedule: worker not configured")
	}
	connectors, err := w.Connectors.RunnableConnectors(ctx)
	if err != nil {
		return err
	}
	enqueued, skipped := 0, 0
	for _, conn := range connectors {
		res, err := w.Enqueuer.Insert(ctx, ConnectorRunArgs{ConnectorID: conn.ID}, nil)
		if err != nil {
			return fmt.Errorf("jobs: connector_schedule: enqueue %s (%s): %w", conn.Slug, conn.ID, err)
		}
		if res.UniqueSkippedAsDuplicate {
			skipped++
			continue
		}
		enqueued++
	}
	slog.InfoContext(ctx, "jobs: connector_schedule: fan-out",
		"connectors", len(connectors), "enqueued", enqueued, "skipped", skipped)
	return nil
}
