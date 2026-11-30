package quotes_test

// Lock-order regression tests for POST /quotes/{id}/reject. Before the
// RFQ-first fix the reject tx locked the quote row first and reached for
// rfq_requests second, while rfqprice holds the RFQ row (lockPriceRfq)
// when its supersede reaches for the DRAFT versions — the exact inverted
// pair Postgres answers with 40P01. These tests reproduce the
// interleaving deterministically: a second tenant tx holds FOR UPDATE on
// the RFQ row like a live reprice, the reject is observed blocked on it,
// and only then does the holder run commitQuote's supersede. Post-fix
// the completion order is timing-independent — the reject cannot touch
// the quote row before the holder commits — so the suite fails loudly
// pre-fix (a 40P01 on either side) and can never flake post-fix.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// rfqLock is the held-RFQ-lock fixture: one tenant tx on a second pooled
// connection takes FOR UPDATE on the RFQ row exactly like rfqprice's
// lockPriceRfq, parks until the test asks for the supersede, then runs
// commitQuote's draft-supersede verbatim and commits. Every wait is
// bounded — the holder's ctx caps its acquire, the test bounds the
// drain — so a regression fails the suite instead of hanging it.
type rfqLock struct {
	locked  chan struct{}
	proceed chan struct{}
	done    chan error
	drained bool
	once    sync.Once
}

// holdRfqLock starts the holder goroutine, waits for its RFQ row lock
// and returns the fixture the test drives. The cleanup is registered
// BEFORE the goroutine spawns so a mid-test failure still unblocks the
// holder: a leaked tx would keep its pooled conn and row lock and block
// the teardown.
func holdRfqLock(t *testing.T, db *tenantdb.DB, org, rfq uuid.UUID) *rfqLock {
	t.Helper()
	l := &rfqLock{locked: make(chan struct{}), proceed: make(chan struct{}), done: make(chan error, 1)}
	t.Cleanup(func() { l.releaseAndDrain(t) })
	go l.run(db, org, rfq)
	select {
	case <-l.locked:
	case err := <-l.done:
		l.drained = true
		t.Fatalf("the RFQ lock holder's tenant tx failed before locking: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the RFQ lock holder never acquired the row")
	}
	return l
}

// proceedWithSupersede unblocks the holder past its lock — the test
// calls it once the reject is observed waiting, so the supersede races
// the reject's own acquisitions exactly like a live reprice would.
func (l *rfqLock) proceedWithSupersede() { l.once.Do(func() { close(l.proceed) }) }

// run is the holder goroutine: one tenant tx bounded by a 15s ctx that
// locks the RFQ row, signals locked, parks until proceed, then runs
// commitQuote's supersede verbatim (same WHERE shape, same row set) and
// commits — the exact lock sequence rfqprice's lockPriceRfq → commitQuote
// produces. The result lands in done, buffered so the send never blocks
// after the test drained early.
func (l *rfqLock) run(db *tenantdb.DB, org, rfq uuid.UUID) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	l.done <- db.InTenantTx(ctx, org, func(ctx context.Context, tx pgx.Tx) error {
		var id uuid.UUID
		if err := tx.QueryRow(ctx,
			`SELECT id FROM app.rfq_requests WHERE id = $1 FOR UPDATE`, rfq).Scan(&id); err != nil {
			return err
		}
		close(l.locked)
		<-l.proceed
		if _, err := tx.Exec(ctx, `
			UPDATE app.quotes SET status = 'SUPERSEDED', updated_at = now()
			WHERE rfq_id = $1 AND status = 'DRAFT'`, rfq); err != nil {
			return err
		}
		return nil
	})
}

// releaseAndDrain is the cleanup: unblock the holder (Once — the test's
// explicit proceed may have fired already), then bound the drain of
// done so a wedged holder reports instead of deadlocking the suite.
func (l *rfqLock) releaseAndDrain(t *testing.T) {
	l.once.Do(func() { close(l.proceed) })
	if l.drained {
		return
	}
	select {
	case err := <-l.done:
		require.NoError(t, err, "the RFQ lock holder's tenant tx must commit clean")
	case <-time.After(15 * time.Second):
		t.Error("the RFQ lock holder's tenant tx never returned — its row lock may leak")
	}
}

// waitForRfqLockWait polls pg_stat_activity until a session is observed
// waiting on a lock inside a query touching rfq_requests — the proof the
// reject is inside its tx and blocked on the holder's RFQ row lock
// (post-fix at lockRejectRfq, pre-fix at the park UPDATE). qp_app reads
// query text for same-role sessions, and the wait itself is guaranteed
// because the holder never releases on its own. The observation only
// strengthens pre-fix discrimination — post-fix correctness is
// timing-independent — but the bound turns a never-blocking regression
// into a loud failure instead of a silent pass.
func waitForRfqLockWait(t *testing.T, db *tenantdb.DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		require.NoError(t, db.Pool().QueryRow(context.Background(), `
			SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database()
			  AND state = 'active'
			  AND wait_event_type = 'Lock'
			  AND query LIKE '%rfq_requests%'`).Scan(&n))
		if n > 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the reject never blocked on the held RFQ row lock")
}

// postRejectAsync signs the token in the caller's goroutine (require is
// not goroutine-safe) and fires the HTTP call in a new one — the reject
// is expected to block on the holder's RFQ row lock, so ServeHTTP must
// not occupy the test goroutine. ServeHTTP is safe for concurrent use;
// the recorder is only ever touched by the spawned goroutine.
func postRejectAsync(t *testing.T, rig *rejectRig, userID, orgID, quoteID uuid.UUID, body any) chan *httptest.ResponseRecorder {
	t.Helper()
	raw, err := rig.cfg.SignAccess(userID, uuid.New(), time.Now())
	require.NoError(t, err)
	payload, err := json.Marshal(body)
	require.NoError(t, err)
	out := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/quotes/"+quoteID.String()+"/reject", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: "qp_access", Value: raw})
		req.Header.Set("X-Organization-Id", orgID.String())
		rec := httptest.NewRecorder()
		rig.handler.ServeHTTP(rec, req)
		out <- rec
	}()
	return out
}

// TestRejectLockOrderRfqFirst is the 40P01 regression test: a live
// reprice shape (the holder) owns the RFQ row while the analyst rejects
// the RFQ's DRAFT quote. Pre-fix the reject already held the quote row
// when it blocked on the RFQ, so the holder's supersede reached for a
// lock the reject held while the reject waited for a lock the holder
// held — Postgres killed one side with 40P01. Post-fix the reject
// blocks at its own RFQ acquisition holding nothing, the holder's
// supersede never waits, and once the holder commits the reject reads
// the freshly-superseded row and refuses 409 quote_superseded — exactly
// one winner, no deadlock, correct serialization.
func TestRejectLockOrderRfqFirst(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-lockorder")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	rfq := seedRfq(t, db, org)
	quote := seedQuote(t, db, org, rfq, "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	holder := holdRfqLock(t, db, org, rfq)
	pending := postRejectAsync(t, rig, user, org, quote, rejectBody("buyer walked away"))
	waitForRfqLockWait(t, db)

	// The holder now runs the supersede while the reject is blocked.
	// Post-fix it never waits — the reject holds no quote lock yet —
	// and the holder's commit is what releases the reject afterwards.
	// The cleanup drains the holder and asserts its commit was clean:
	// pre-fix a deadlock sacrifice here already fails the test.
	holder.proceedWithSupersede()

	var rec *httptest.ResponseRecorder
	select {
	case rec = <-pending:
	case <-time.After(15 * time.Second):
		t.Fatal("the reject never returned — a blocking regression is back")
	}
	assert.Equal(t, http.StatusConflict, rec.Code,
		"the serialized reject refuses the superseded version, not a 40P01 500: %s", rec.Body.String())
	assert.JSONEq(t, `{"error":"quote_superseded","message":"this quote version was superseded — act on the latest version"}`,
		rec.Body.String(), "no 500 — no side died to 40P01")

	q := loadReject(t, db, org, quote)
	assert.Equal(t, "SUPERSEDED", q.Status, "the holder's supersede won the serialization")
	assert.Nil(t, q.RejectedAt, "the refused reject never stamped")
	n, _ := auditRows(t, db, org, "quote.rejected")
	assert.Equal(t, 0, n, "a refused reject writes no rejection audit")
}

// TestRejectAlreadyParkedRfq exercises the park-over-park write: the
// RFQ is already NEEDS_REVIEW/QUOTE_REJECTED (an earlier rejection the
// reprocess has not picked up yet) when the reject lands. The endpoint
// still answers 200, the park keeps its shape — the overwrite is the
// same values, never a clobber — and the quote stamps normally.
func TestRejectAlreadyParkedRfq(t *testing.T) {
	db := testenv.Open(t)
	rig := newRejectRig(t, db)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "reject-parked")
	user := seedUser(t)
	seedMembership(t, org, user, platform.RoleOwner)
	rfq := seedRfq(t, db, org)
	quote := seedQuote(t, db, org, rfq, "DRAFT", pricingJSON(t, 100, 115), renderedKey(org))

	// Pre-park the RFQ exactly as a prior rejection left it — inside
	// the tenant tx, since rfq_requests is FORCE RLS.
	require.NoError(t, db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			UPDATE app.rfq_requests
			SET status = 'NEEDS_REVIEW', review_reason = 'QUOTE_REJECTED', updated_at = now()
			WHERE id = $1`, rfq)
		return err
	}))

	rec := rig.postReject(t, user, org, quote, rejectBody("still too high"))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	q := loadReject(t, db, org, quote)
	assert.Equal(t, "REJECTED", q.Status)
	require.NotNil(t, q.RejectedAt)
	status, reason := rfqPark(t, db, org, rfq)
	assert.Equal(t, "NEEDS_REVIEW", status, "the park is not clobbered")
	assert.Equal(t, "QUOTE_REJECTED", reason)
	n, _ := auditRows(t, db, org, "quote.rejected")
	assert.Equal(t, 1, n, "the first rejection of THIS version still audits")
}
