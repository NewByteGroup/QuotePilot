package webapi

// The `approval` block of GET /v1/quotes/{quoteId} (issue #120): a
// read-only fold of the latest quote version into the contract's
// QuoteApproval — the approve handle, the readiness the approve
// endpoint's own refusal order computes, the S5 send's authoritative
// state, the render flag and the recipient quote_send would use.
// Nothing here locks a row, mutates or touches object storage.

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// app.quote_status values the readiness decision reads — the enum words
// internal/quotes/approve.go switches on (DRAFT carries no check of its
// own; SUPERSEDED and APPROVED_SENT are the terminal refusals).
const (
	quoteStatusSuperseded   = "SUPERSEDED"
	quoteStatusApprovedSent = "APPROVED_SENT"
)

// approvalFor folds the latest version into the contract block. out is
// the already-decoded pricing envelope — the margin gate is the same
// pricing.Output.NegativeMargin the approve endpoint runs, so the
// button state can never disagree with what POST /quotes/{id}/approve
// would answer.
func approvalFor(
	ctx context.Context,
	tx pgx.Tx,
	rfq detailRow,
	q quoteRow,
	hasQuote bool,
	out pricing.Output,
) (authapi.QuoteApproval, error) {
	block := authapi.QuoteApproval{
		Readiness: readinessFor(q, hasQuote, out),
		SendState: authapi.SendNone,
		PdfReady:  q.pdfKey != nil && *q.pdfKey != "",
	}
	if hasQuote {
		id := openapi_types.UUID(q.id)
		block.QuoteVersionID = &id
		version := q.version
		block.Version = &version
		state, err := sendStateFor(ctx, tx, q)
		if err != nil {
			return block, err
		}
		block.SendState = state
	}
	if to, ok := platform.SendRecipient(rfq.customerEmail); ok {
		addr := openapi_types.Email(to)
		block.ExpectedRecipient = &addr
	}
	return block, nil
}

// readinessFor mirrors approve()'s refusal order verbatim (spec section
// 4 "Approval"): missing version, superseded, already approved,
// negative margin, then the unrendered-PDF refusal (#121). A version
// that clears every gate is the only ready one.
func readinessFor(q quoteRow, hasQuote bool, out pricing.Output) authapi.ApprovalReadiness {
	reason := authapi.ReasonOk
	switch {
	case !hasQuote:
		reason = authapi.ReasonNotFound
	case q.status == quoteStatusSuperseded:
		reason = authapi.ReasonSuperseded
	case q.approvedAt != nil || q.status == quoteStatusApprovedSent:
		reason = authapi.ReasonAlreadyApproved
	case out.NegativeMargin():
		reason = authapi.ReasonNegativeMargin
	case q.pdfKey == nil || *q.pdfKey == "":
		reason = authapi.ReasonQuoteNotRendered
	}
	return authapi.ApprovalReadiness{
		Ready:  reason == authapi.ReasonOk,
		Reason: reason,
	}
}

// sendStateFor derives the S5 state from authoritative signals only —
// the stored provider message id, the send job's river state and the
// refusal audit row — so a signal gap reads unknown rather than a
// guessed none. River job rows are reaped, so a terminal-looking gap
// falls back to the audit trail before unknown.
func sendStateFor(ctx context.Context, tx pgx.Tx, q quoteRow) (authapi.QuoteSendState, error) {
	if q.sentMessageID != nil && *q.sentMessageID != "" {
		return authapi.SendSent, nil
	}
	state, found, err := latestSendJobState(ctx, tx, q.id)
	if err != nil {
		return "", err
	}
	if found {
		switch state {
		case "available", "pending", "retryable", "running", "scheduled":
			// The live vocabulary of jobs/envelope.go's liveJobStates,
			// duplicated rather than imported: the read surface must not
			// depend on the worker package for a constant list.
			return authapi.SendQueued, nil
		case "cancelled", "discarded":
			return authapi.SendFailed, nil
		}
		// "completed" without the sent flag is bookkeeping drift, and an
		// unrecognized state is contract drift — both fall through to the
		// audit check, then unknown. Never guessed.
	}
	refused, err := sendRefusedAudited(ctx, tx, q.id)
	if err != nil {
		return "", err
	}
	if refused {
		return authapi.SendFailed, nil
	}
	if q.approvedAt != nil {
		return authapi.SendUnknown, nil
	}
	return authapi.SendNone, nil
}

// latestSendJobState reads the newest quote_send row's state for the
// version — the job checkpoint the send worker's claim lifecycle moves
// through. river_job is shared-schema (no RLS), so the lookup is scoped
// by args->>'quote_id', the same key the (kind, entity) uniqueness uses.
func latestSendJobState(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) (string, bool, error) {
	var state string
	err := tx.QueryRow(ctx, `
		SELECT state::text FROM river.river_job
		WHERE kind = 'quote_send' AND args->>'quote_id' = $1
		ORDER BY id DESC LIMIT 1`, quoteID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("webapi: detail: send job state on %s: %w", quoteID, err)
	}
	return state, true, nil
}

// sendRefusedAudited reports whether the send worker recorded a
// deterministic refusal — the audit row outlives the river job row that
// reaping removes, so it is the durable failure signal.
func sendRefusedAudited(ctx context.Context, tx pgx.Tx, quoteID uuid.UUID) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM app.tenant_audit_logs
			WHERE action = 'quote.send_refused'
			  AND entity_type = 'quote' AND entity_id = $1
		)`, quoteID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("webapi: detail: send refusal audit on %s: %w", quoteID, err)
	}
	return exists, nil
}
