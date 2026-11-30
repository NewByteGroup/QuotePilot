package auth

import (
	"context"
	"errors"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
)

// QuoteActions is the quote-lifecycle surface the strict server delegates
// to — internal/quotes provides it (POST /quotes/{id}/approve, /reject
// and /edit today). oapi-codegen emits one
// StrictServerInterface for the whole contract, so this surface must
// expose each operation even though the handlers live in their own
// package.
type QuoteActions interface {
	ApproveQuote(ctx context.Context, request authapi.ApproveQuoteRequestObject) (authapi.ApproveQuoteResponseObject, error)
	RejectQuote(ctx context.Context, request authapi.RejectQuoteRequestObject) (authapi.RejectQuoteResponseObject, error)
	EditQuote(ctx context.Context, request authapi.EditQuoteRequestObject) (authapi.EditQuoteResponseObject, error)
}

// ApproveQuote forwards to the injected QuoteActions. It is assigned
// post-build — the same seam assignment shape as
// jobs.RfqIngestWorker.Inserter — because the delegate needs the River
// client for the in-transaction send enqueue, and the client exists only
// after the worker registry is built. A nil delegate means a wiring bug,
// which surfaces through writeInternal like any other server fault rather
// than answering 200 on an unwired route.
func (e *Endpoints) ApproveQuote(ctx context.Context, req authapi.ApproveQuoteRequestObject) (authapi.ApproveQuoteResponseObject, error) {
	if e.Quotes == nil {
		return nil, errors.New("auth: approve quote: actions not wired")
	}
	return e.Quotes.ApproveQuote(ctx, req)
}

// RejectQuote forwards to the injected QuoteActions — the same delegate
// object serves every /quotes/{id}/* action (issue #123).
func (e *Endpoints) RejectQuote(ctx context.Context, req authapi.RejectQuoteRequestObject) (authapi.RejectQuoteResponseObject, error) {
	if e.Quotes == nil {
		return nil, errors.New("auth: reject quote: actions not wired")
	}
	return e.Quotes.RejectQuote(ctx, req)
}

// EditQuote forwards to the injected QuoteActions — the same delegate
// object serves every /quotes/{id}/* action (issue #122).
func (e *Endpoints) EditQuote(ctx context.Context, req authapi.EditQuoteRequestObject) (authapi.EditQuoteResponseObject, error) {
	if e.Quotes == nil {
		return nil, errors.New("auth: edit quote: actions not wired")
	}
	return e.Quotes.EditQuote(ctx, req)
}
