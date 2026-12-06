package jobs

// fxptaxsync.go — fx_ptax_sync (spec 2026-12-01): the platform-global
// daily PTAX warm-up. River invokes it at 06:15 America/Sao_Paulo via a
// custom PeriodicSchedule (no cron dependency), and each run refreshes
// the rolling 14-day lookback ending on that São Paulo date. The job is
// deliberately outside tenant transactions: app.fx_rates is shared
// reference data, and its rows are immutable/upsert-idempotent.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

const (
	// fxPTAXSyncTimeout covers two currency fetches plus their upserts.
	// The fetcher itself has a shorter per-request timeout; this is the
	// outer River deadline.
	fxPTAXSyncTimeout = 90 * time.Second
	// fxPTAXLookbackDays reaches back to the pricing engine's inclusive
	// 14-calendar-day canonical window. PTAX rows are immutable, so the
	// overlap between adjacent runs is intentional idempotent insurance.
	fxPTAXLookbackDays = 14
)

// fxPTAXSyncCurrencies is the initial mandatory set. USD prices the
// canonical pivot and EUR is a first-class tariff currency. Other
// currencies are still warmed by pricing-time extraction when needed.
var fxPTAXSyncCurrencies = []string{"EUR", "USD"}

// FXPTAXSyncArgs is deliberately empty: the sync is global reference-data
// maintenance, so the kind alone is its whole payload.
type FXPTAXSyncArgs struct{}

// Kind returns the River job kind.
func (FXPTAXSyncArgs) Kind() string { return "fx_ptax_sync" }

// InsertOpts uses the default queue and the args-unique tag. Empty args
// collapse uniqueness to one live fx_ptax_sync at a time; because the
// upserts are idempotent, overlap is safe and duplication is pointless.
func (FXPTAXSyncArgs) InsertOpts() river.InsertOpts {
	return entityUnique(river.QueueDefault)
}

// FXPTAXSyncWorker refreshes the shared PTAX table through the same
// fx.Syncer seam the pricing worker uses.
type FXPTAXSyncWorker struct {
	river.WorkerDefaults[FXPTAXSyncArgs]
	// FX is the production-shaped sync seam; tests inject a recorder.
	FX FXSyncer
	// clock is injectable so the São Paulo date boundary is deterministic
	// in tests. nil means time.Now, which is production's zero-value path.
	clock func() time.Time
	// loc is loaded once at construction so a missing tzdata fails the
	// process at startup instead of silently shifting the PTAX window by
	// a day (same reasoning as NewSaoPaulo0615Schedule).
	loc *time.Location
}

// NewFXPTAXSyncWorker builds the worker; clock may be nil in production
// wiring that wants time.Now. It fails when the America/Sao_Paulo zone
// cannot be loaded, because falling back to UTC would shift the window.
//
//	worker, err := NewFXPTAXSyncWorker(syncer, time.Now)
func NewFXPTAXSyncWorker(syncer FXSyncer, clock func() time.Time) (*FXPTAXSyncWorker, error) {
	if clock == nil {
		clock = time.Now
	}
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return nil, fmt.Errorf("jobs: fx_ptax_sync: load America/Sao_Paulo: %w", err)
	}
	return &FXPTAXSyncWorker{FX: syncer, clock: clock, loc: loc}, nil
}

// Timeout bounds one run (documented on the constant).
func (w *FXPTAXSyncWorker) Timeout(*river.Job[FXPTAXSyncArgs]) time.Duration {
	return fxPTAXSyncTimeout
}

// Work syncs the window ending on the run's São Paulo calendar date. A
// fetch or upsert error propagates so River retries; the log deliberately
// carries only counts/currencies and an error class — never rates,
// margins, tenant ids, or tenant content.
func (w *FXPTAXSyncWorker) Work(ctx context.Context, _ *river.Job[FXPTAXSyncArgs]) error {
	if w.FX == nil {
		return errors.New("jobs: fx_ptax_sync: syncer not configured")
	}
	until := saoPauloDate(w.clock(), w.loc)
	since := until.AddDate(0, 0, -fxPTAXLookbackDays)
	if err := w.FX.EnsurePTAX(ctx, append([]string{}, fxPTAXSyncCurrencies...), since, until); err != nil {
		slog.WarnContext(ctx, "jobs: fx_ptax_sync: PTAX sync failed",
			"currencies", len(fxPTAXSyncCurrencies),
			"currency_set", fxPTAXSyncCurrencies,
			"error_class", fxPTAXErrorClass(err))
		return err
	}
	slog.InfoContext(ctx, "jobs: fx_ptax_sync: PTAX sync complete",
		"currencies", len(fxPTAXSyncCurrencies),
		"currency_set", fxPTAXSyncCurrencies,
		"window_days", fxPTAXLookbackDays)
	return nil
}

// fxPTAXErrorClass is intentionally coarse. Raw errors can include URLs,
// driver detail, or future provider text; the observability contract
// wants a stable class, not payload-bearing diagnostics.
func fxPTAXErrorClass(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	default:
		return "ptax_fetch_or_upsert"
	}
}

// saoPauloDate projects the instant onto the America/Sao_Paulo calendar
// and returns that date at UTC midnight. fx.EnsurePTAX formats dates
// only, so the UTC midnight is just a canonical representation — it is
// never treated as a São Paulo wall-clock instant.
func saoPauloDate(now time.Time, loc *time.Location) time.Time {
	local := now.In(loc)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
}

// SaoPaulo0615Schedule is River's PeriodicSchedule for the daily 06:15
// São Paulo wall-clock tick. Implementing the interface directly avoids
// a cron dependency and, more importantly, avoids the naive 24h offsets
// that skip or repeat runs around timezone transitions. The returned
// instant is UTC because River compares scheduler instants in UTC.
type SaoPaulo0615Schedule struct {
	loc *time.Location
}

// NewSaoPaulo0615Schedule loads the tzdb zone explicitly. Returning an
// error at process construction is better than silently running at UTC.
func NewSaoPaulo0615Schedule() (*SaoPaulo0615Schedule, error) {
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		return nil, fmt.Errorf("jobs: fx_ptax_sync: load America/Sao_Paulo: %w", err)
	}
	return &SaoPaulo0615Schedule{loc: loc}, nil
}

// Next returns the next 06:15 São Paulo instant strictly after current.
// Constructing the candidate in the zone lets the tzdb choose the correct
// UTC offset instead of arithmetic ever assuming one.
func (s *SaoPaulo0615Schedule) Next(current time.Time) time.Time {
	local := current.In(s.loc)
	next := time.Date(local.Year(), local.Month(), local.Day(), 6, 15, 0, 0, s.loc)
	if !next.After(local) {
		next = next.AddDate(0, 0, 1)
	}
	return next.UTC()
}
