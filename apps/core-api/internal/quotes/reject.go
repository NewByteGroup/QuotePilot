package quotes

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// statusRejected is the terminal stamp POST /quotes/{id}/reject writes
// (migration 0021). A REJECTED version is read-only history: never
// approved, never sent, never deleted — the customer's path forward is
// a new DRAFT version.
const statusRejected = "REJECTED"

// rejectReasonMax mirrors RejectQuoteRequest.reason's maxLength — the
// handler enforces it because oapi-codegen binds without validating.
const rejectReasonMax = 2000

// RejectQuote implements POST /quotes/{id}/reject (issue #123). The
// middleware chain (Authenticate + ResolveTenant + RequireRole(OWNER,
// PRICING_ANALYST)) has already proven identity, membership and role;
// a missing ctx pair means a mis-mounted route and answers the uniform
// 401 like approve's rule.
func (e *Endpoints) RejectQuote(
	ctx context.Context,
	req authapi.RejectQuoteRequestObject,
) (authapi.RejectQuoteResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	userID, ok2 := platform.UserID(ctx)
	if !ok || !ok2 {
		return rejectUnauthenticated(), nil
	}
	reason, err := rejectReason(req)
	if err != nil {
		return rejectOutcome{kind: kindRejectInvalid}.response(uuid.UUID(req.ID)), nil
	}
	out, err := e.reject(ctx, orgID, userID, uuid.UUID(req.ID), reason)
	if err != nil {
		return nil, err
	}
	return out.response(uuid.UUID(req.ID)), nil
}

// rejectReason validates the required free-text cause: trimmed, 1..2000
// runes — whitespace-only fails like the empty string (the stored reason
// must be readable). The trimmed form is what persists, so the audit and
// the column never carry leading/trailing noise.
func rejectReason(req authapi.RejectQuoteRequestObject) (string, error) {
	if req.Body == nil {
		return "", errors.New("quotes: reject: body is required")
	}
	reason := strings.TrimSpace(req.Body.Reason)
	if reason == "" {
		return "", errors.New("quotes: reject: reason is required")
	}
	if len([]rune(reason)) > rejectReasonMax {
		return "", fmt.Errorf("quotes: reject: reason exceeds %d characters", rejectReasonMax)
	}
	return reason, nil
}

// rejectKind is what the tenant transaction decided; response() maps it
// onto the contract's status codes. kindRejectInvalid never reaches the
// tx — validation refuses before the row lock.
type rejectKind int

const (
	kindRejectedNow rejectKind = iota
	kindAlreadyRejected
	kindRejectNotFound
	kindRejectSuperseded
	kindRejectNotDraft
	kindRejectInvalid
)

// rejectOutcome carries the decision plus the stored stamp the 200 body
// needs — for a no-op those are the first rejection's values, so a
// re-reject answers byte-identically (approve's no-op philosophy).
type rejectOutcome struct {
	kind       rejectKind
	rejectedAt time.Time
	rejectedBy uuid.UUID
}

// reject runs the whole Rejection contract inside one InTenantTx: lock →
// refuse → stamp → audit. Nothing enqueues — rejection never sends.
func (e *Endpoints) reject(
	ctx context.Context,
	orgID, userID, quoteID uuid.UUID,
	reason string,
) (rejectOutcome, error) {
	var out rejectOutcome
	err := e.runner.InTenantTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		q, found, err := lockQuote(ctx, tx, quoteID)
		if err != nil {
			return fmt.Errorf("quotes: reject: lock %s: %w", quoteID, err)
		}
		if !found {
			out = rejectOutcome{kind: kindRejectNotFound}
			return nil
		}
		// Refusal order mirrors approve: a retired version refuses first,
		// then the terminal statuses — REJECTED no-ops on its stored
		// stamp; approved/sent versions are read-only history.
		switch {
		case q.status == statusSuperseded:
			out = rejectOutcome{kind: kindRejectSuperseded}
			return nil
		case q.status == statusRejected:
			// The no-op: a re-reject returns the first stamp. REJECTED
			// without the stamp is data drift (the trio CHECK guarantees
			// the fields move together), surfaced as a fault rather than
			// a false success — approve's own drift rule.
			if q.rejectedAt == nil || q.rejectedBy == nil {
				return fmt.Errorf("quotes: reject: quote %s is %s without a rejection stamp", quoteID, q.status)
			}
			out = rejectOutcome{
				kind:       kindAlreadyRejected,
				rejectedAt: *q.rejectedAt,
				rejectedBy: *q.rejectedBy,
			}
			return nil
		case q.approvedAt != nil || q.status == statusApprovedSent:
			out = rejectOutcome{kind: kindRejectNotDraft}
			return nil
		}
		return rejectStamp(ctx, tx, orgID, userID, q, reason, &out)
	})
	return out, err
}

// rejectStamp is the commit sequence: status + the rejection trio, the
// parent RFQ parked for repricing, then the quote.rejected audit row —
// all in this tx. The park is the same NEEDS_REVIEW shape rfqprice
// writes for its business parks: rejection is the analyst's signal to
// re-quote, so the review queue picks the RFQ up and the reprocess gate
// admits it — DecideResume finds no DRAFT (REJECTED is invisible to its
// probe) and resumes at rfq_price, minting the replacement version.
// Quote→RFQ is the documented lock order (the inverse direction only
// ever probes NOWAIT), so the UPDATE can never deadlock a live render.
func rejectStamp(
	ctx context.Context,
	tx pgx.Tx,
	orgID, userID uuid.UUID,
	q quoteRow,
	reason string,
	out *rejectOutcome,
) error {
	var rejectedAt time.Time
	err := tx.QueryRow(ctx, `
		UPDATE app.quotes
		SET status = 'REJECTED', rejected_at = now(),
		    rejected_by_user_id = $2, rejection_reason = $3,
		    updated_at = now()
		WHERE id = $1 RETURNING rejected_at`,
		q.id, userID, reason).Scan(&rejectedAt)
	if err != nil {
		return fmt.Errorf("quotes: reject: stamp %s: %w", q.id, err)
	}
	if _, err := tx.Exec(ctx, `
		UPDATE app.rfq_requests
		SET status = 'NEEDS_REVIEW', review_reason = 'QUOTE_REJECTED', updated_at = now()
		WHERE id = $1 AND status <> 'IGNORED'`, q.rfqID); err != nil {
		return fmt.Errorf("quotes: reject: park rfq %s: %w", q.rfqID, err)
	}
	if err := audit(ctx, tx, orgID, &userID, "quote.rejected", q.id,
		map[string]any{
			"quote_number": q.quoteNumber,
			"version":      q.version,
			"reason":       reason,
		}); err != nil {
		return err
	}
	*out = rejectOutcome{
		kind:       kindRejectedNow,
		rejectedAt: rejectedAt,
		rejectedBy: userID,
	}
	return nil
}

// response maps the decision onto the contract's status codes.
func (o rejectOutcome) response(quoteID uuid.UUID) authapi.RejectQuoteResponseObject {
	switch o.kind {
	case kindRejectedNow, kindAlreadyRejected:
		return authapi.RejectQuote200JSONResponse{
			ID:               quoteID.String(),
			Status:           authapi.REJECTED,
			RejectedAt:       o.rejectedAt,
			RejectedByUserID: o.rejectedBy.String(),
		}
	case kindRejectNotFound:
		return authapi.RejectQuote404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}
	case kindRejectSuperseded:
		return authapi.RejectQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteSuperseded)),
		}
	case kindRejectNotDraft:
		return authapi.RejectQuote409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteNotDraft)),
		}
	case kindRejectInvalid:
		return authapi.RejectQuote422JSONResponse{
			UnprocessableEntityJSONResponse: authapi.UnprocessableEntityJSONResponse(authapi.NewError(authapi.ErrorCodeValidationFailed)),
		}
	}
	return authapi.RejectQuote500JSONResponse{
		InternalErrorJSONResponse: authapi.InternalErrorJSONResponse(authapi.NewError(authapi.ErrorCodeInternal)),
	}
}

// rejectUnauthenticated is the fail-closed answer for a mis-mounted
// route — the same body the middleware emits for a bad token.
func rejectUnauthenticated() authapi.RejectQuoteResponseObject {
	return authapi.RejectQuote401JSONResponse{
		UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
	}
}
