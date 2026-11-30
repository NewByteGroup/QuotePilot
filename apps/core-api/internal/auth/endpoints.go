package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
)

// InTxFunc runs fn against a Store bound to one transaction — plus the raw
// pgx.Tx that transaction runs on, because the login flow's staged River
// insert lands on the driver tx, not on the Store's view of it. An endpoint
// whose flow must commit several writes atomically hands its whole body to
// it: fn's error abandons the transaction, a nil return commits it.
// Production passes store.InStorePgxTx; the fake rigs pass a direct call
// (the in-memory Querier has no Begin, so their raw tx is nil), which
// drives the same flow without a real BEGIN — real-Postgres tests prove
// the atomicity itself.
//
//	endpoints := auth.NewEndpoints(cfg, store, store.InStorePgxTx, runner, enqueue, ipLimiter, emailLimiter, time.Now)
type InTxFunc func(context.Context, func(*platform.Store, pgx.Tx) error) error

// EnqueueMailFunc stages the magic-link send inside the login transaction:
// the auth_mail_outbox row is written by the same tx, and the job carries
// the outbox id only — never the link, which river_job's qp_app-readable
// args would expose as a second live credential (migration 0004).
// Production wires the River client's InsertTx adapted to AuthMailArgs; the
// fake rigs capture the id and return an injected error.
//
//	err := enqueue(ctx, tx, outboxID)
type EnqueueMailFunc func(ctx context.Context, tx pgx.Tx, outboxID uuid.UUID) error

// Endpoints implements authapi.StrictServerInterface for the six-route
// auth/session surface (spec section 8). Dependencies are concrete types so
// tests drive the real Store and Limiter logic behind a stubbed Querier and
// a fake enqueue — the seams are the platform package's own interfaces, and
// the runner seam is the one tenantdb exports (inbox and jobs already hold
// the same interface).
type Endpoints struct {
	cfg          *platform.Config
	store        *platform.Store
	inTx         InTxFunc
	runner       tenantdb.TenantRunner
	enqueue      EnqueueMailFunc
	ipLimiter    *platform.Limiter
	emailLimiter *platform.Limiter
	now          func() time.Time
	// Quotes serves the /quotes/{id}/* action routes on this same strict
	// surface; assigned post-build in cmd/server (approve needs the River
	// client for the in-transaction send enqueue — the same post-build
	// assignment as jobs.RfqIngestWorker.Inserter). Nil fails the call
	// loudly.
	Quotes QuoteActions
	// Web serves the four /v1/* read-surface routes on this same strict
	// surface; assigned post-build in cmd/server alongside Quotes. Nil
	// fails the call loudly.
	Web WebAPI
	// Reprocessor serves POST /v1/rfqs/{id}/reprocess on this same strict
	// surface; assigned post-build in cmd/server alongside Quotes (it
	// needs the River client for the in-transaction resume enqueue). Nil
	// fails the call loudly.
	Reprocessor RfqReprocessor
	// Ops serves the three /ops/* read routes on this same strict surface;
	// assigned post-build in cmd/server alongside Web (the delegate reads
	// the Layer C catalog through inboxdb and quarantine through the
	// function family). Nil fails the call loudly.
	Ops OpsAPI
}

var _ authapi.StrictServerInterface = (*Endpoints)(nil)

// NewEndpoints binds the auth surface to its dependencies. runner is the
// tenant transaction GET /me/organization reads through — the only route on
// this surface that enters a tenant tx. The two limiters are the spec
// section 8.1 pair — production wires them as
// platform.NewLimiter(platform.LoginIPCapacity, platform.LimitWindow, time.Now)
// and the LoginEmailCapacity twin; tests inject small capacities on a fake
// clock. inTx is the atomic-write seam (production: store.InStorePgxTx —
// the magic-link exchange AND the login staging are one transaction, not a
// sequence of commits), and enqueue is the durable-send seam inside it
// (production: the River client's InsertTx — the worker owns the send, so
// no MailSender is wired here at all). now is shared with the limiters so
// token expiry and bucket refill read one time source.
//
//	endpoints := auth.NewEndpoints(cfg, store, store.InStorePgxTx, db, enqueue, ipLimiter, emailLimiter, time.Now)
func NewEndpoints(
	cfg *platform.Config,
	store *platform.Store,
	inTx InTxFunc,
	runner tenantdb.TenantRunner,
	enqueue EnqueueMailFunc,
	ipLimiter, emailLimiter *platform.Limiter,
	now func() time.Time,
) *Endpoints {
	return &Endpoints{
		cfg:          cfg,
		store:        store,
		inTx:         inTx,
		runner:       runner,
		enqueue:      enqueue,
		ipLimiter:    ipLimiter,
		emailLimiter: emailLimiter,
		now:          now,
	}
}

// NewServer mounts the endpoints exactly as production will (authapi/doc.go):
// the strict handler carries the ctx-planting pair (ExtractClientIP for the
// login limiter, ExtractRefreshCookie for the refresh/logout cookie) plus
// the two strict hooks, and the std wrapper carries the binding-failure
// hook, so every rejection is one of the spec section 7 {error, message}
// bodies — never http.Error text. The returned handler routes all six
// contract paths itself and caps JSON bodies before the generated binder
// can read them; cmd/server mounts it alongside the inbox surface.
//
//	http.ListenAndServe(addr, auth.NewServer(endpoints))
func NewServer(endpoints *Endpoints) http.Handler {
	strict := authapi.NewStrictHandlerWithOptions(
		endpoints,
		[]authapi.StrictMiddlewareFunc{ExtractClientIP, ExtractRefreshCookie},
		authapi.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  writeBadRequest,
			ResponseErrorHandlerFunc: writeInternal,
		})
	return limitBody(authapi.HandlerWithOptions(strict, authapi.StdHTTPServerOptions{
		ErrorHandlerFunc: writeBadRequest,
	}))
}

// maxJSONBody caps every request body on the strict surface — the routes
// each carry one small JSON object, so anything larger is hostile, not
// bigger.
const maxJSONBody = 8 << 10

// maxQuoteActionBody widens the cap only for the quote action routes:
// the contract's 2,000-character rejection reason escapes to 24 KiB when
// a client sends astral-plane text as \uXXXX\uXXXX pairs, so the shared
// 8 KiB cap would reject valid reasons purely by encoding.
const maxQuoteActionBody = 32 << 10

// limitBody caps request bodies before the generated binder reads them —
// an oversized body dies as a uniform 400, spending no limiter budget and
// bounded parse effort. The declared length is checked up front so a short
// object riding before megabytes of trailing data cannot slip past. The
// whole bounded body is then buffered and checked for a single JSON
// document: the generated binder decodes one value and never reads the
// tail, so `{"reason":"x"} <garbage>` must die here, before a terminal
// action like reject can commit on a malformed request.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cap := int64(maxJSONBody)
		if isQuoteActionPath(r.URL.Path) {
			cap = int64(maxQuoteActionBody)
		}
		if r.ContentLength > cap {
			writeError(w, http.StatusBadRequest, authapi.ErrorCodeBadRequest)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, cap)
		if r.ContentLength != 0 {
			body, err := io.ReadAll(r.Body)
			if err != nil || !singleJSONDoc(body) {
				writeError(w, http.StatusBadRequest, authapi.ErrorCodeBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
		}
		next.ServeHTTP(w, r)
	})
}

// isQuoteActionPath matches the state-changing quote routes whose bodies
// carry free text — /quotes/{id}/reject and /quotes/{id}/edit.
func isQuoteActionPath(path string) bool {
	if !strings.HasPrefix(path, "/quotes/") {
		return false
	}
	return strings.HasSuffix(path, "/reject") || strings.HasSuffix(path, "/edit")
}

// singleJSONDoc reports whether the bounded body decodes as exactly one
// JSON value — Decode ignores trailing bytes, so a second decode must
// return io.EOF for the body to be well formed.
func singleJSONDoc(body []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(body))
	var v any
	if err := dec.Decode(&v); err != nil {
		return false
	}
	return errors.Is(dec.Decode(&v), io.EOF)
}

// writeBadRequest turns a JSON-bind failure into the uniform 400 (spec
// section 7): malformed bodies carry no information worth distinguishing.
func writeBadRequest(w http.ResponseWriter, _ *http.Request, _ error) {
	writeError(w, http.StatusBadRequest, authapi.ErrorCodeBadRequest)
}

// writeInternal collapses every handler-side failure — driver error, mint
// failure, a rolled-back staging transaction — into the same 500: a server
// fault is not an enumeration signal, so no detail of it crosses the wire.
// (Provider mail failures never reach this hook: sends run in the
// auth_mail_send worker off the response path entirely — migration 0004.)
func writeInternal(w http.ResponseWriter, _ *http.Request, _ error) {
	writeError(w, http.StatusInternalServerError, authapi.ErrorCodeInternal)
}

// writeError emits the contract's Error shape with the same content type the
// generated Visit*Response writers set (platform.writeError's twin — it is
// unexported there). NewError fills the message member with the code's
// default copy (issue #61), and the JSON encoder adds the trailing newline
// every generated error body already carries.
func writeError(w http.ResponseWriter, status int, code authapi.ErrorCode) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(authapi.NewError(code))
}
