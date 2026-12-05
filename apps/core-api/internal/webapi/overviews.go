package webapi

// overviews.go — GET /v1/connectors/overview and GET /v1/repairs/overview:
// the settings console's shared-source pages. Both wrap the same Layer C
// domain the /ops surface reads — app.connectors, app.healing_sessions
// and app.public_snapshots are platform-global and qp_app keeps SELECT —
// but scoped to the caller's organization through
// organization_connector_preferences: a disabled source drops out of
// every card, queue item, session row and counter here, so the org sees
// its own sources while /ops keeps the platform-wide view. Reads run
// inside InTenantReadTx like the inbox: the pinned tenant GUC is what
// scopes the Layer B preference join — the Layer C tables themselves
// carry no RLS at all.
//
// Connector kind follows the slug convention ratified as the v1 truth;
// the fields the domain still cannot express 1:1 — queue states,
// mid-flight event timestamps, session numbers — follow the derivations
// documented in docs/plans/web-settings-api-decisions-overviews.md.

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// The app.connector_status / app.healing_status text forms (migration
// 0002) — compared as ::text like the ops reads, so no enum casts.
const (
	connectorHealthy  = "HEALTHY"
	connectorDegraded = "DEGRADED"
	connectorHealing  = "HEALING"

	sessionOpen    = "OPEN"
	sessionPRReady = "PR_READY"
	sessionMerged  = "MERGED"
	sessionFailed  = "FAILED"
)

// Repair counters read a rolling week; snapshot and failure counters a
// rolling day. Both slide off the injected clock — never time.Now inside
// the tx.
const (
	repairStatsWindow = 7 * 24 * time.Hour
	recentDataWindow  = 24 * time.Hour
)

// enabledConnectorFilter is the org-scope fragment every overview query
// shares: inside InTenantReadTx the preferences table is RLS-narrowed to
// the pinned org, so a missing row means the tenant never disabled the
// source (the column's own DEFAULT true governs).
const enabledConnectorFilter = `
	NOT EXISTS (
		SELECT 1 FROM app.organization_connector_preferences AS p
		WHERE p.connector_id = c.id AND NOT p.enabled
	)`

// repairAggregates is the one-row session tally both endpoints' stats
// read — opened in the window, opened today, resolved/escalated in the
// window and the mean repair duration.
type repairAggregates struct {
	opened7d    int
	opened24h   int
	resolved7d  int
	escalated7d int
	mttrMinutes int
}

func (e *Endpoints) GetConnectorOverview(ctx context.Context, _ authapi.GetConnectorOverviewRequestObject) (authapi.GetConnectorOverviewResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetConnectorOverview401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var page authapi.ConnectorOverview
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = connectorOverview(ctx, tx, e.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetConnectorOverview200JSONResponse(page), nil
}

// GetRepairOverview implements GET /v1/repairs/overview — same org gate
// and one-tx snapshot as the connector page.
func (e *Endpoints) GetRepairOverview(ctx context.Context, _ authapi.GetRepairOverviewRequestObject) (authapi.GetRepairOverviewResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetRepairOverview401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var page authapi.RepairOverview
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		page, err = repairOverview(ctx, tx, e.now())
		return err
	})
	if err != nil {
		return nil, err
	}
	return authapi.GetRepairOverview200JSONResponse(page), nil
}

// connectorOverview assembles cards + stats + live repair off one tx.
func loadRepairAggregates(ctx context.Context, tx pgx.Tx, now time.Time) (repairAggregates, error) {
	var a repairAggregates
	err := tx.QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE h.created_at >= $1),
		       count(*) FILTER (WHERE h.created_at >= $2),
		       count(*) FILTER (WHERE h.status = 'MERGED' AND h.resolved_at >= $1),
		       count(*) FILTER (WHERE h.status = 'FAILED' AND h.resolved_at >= $1),
		       coalesce(round(avg(extract(epoch from (h.resolved_at - h.created_at)) / 60)
		         FILTER (WHERE h.resolved_at IS NOT NULL AND h.resolved_at >= $1))::int, 0)
		FROM app.healing_sessions AS h
		JOIN app.connectors AS c ON c.id = h.connector_id
		WHERE `+enabledConnectorFilter,
		now.Add(-repairStatsWindow), now.Add(-recentDataWindow)).
		Scan(&a.opened7d, &a.opened24h, &a.resolved7d, &a.escalated7d, &a.mttrMinutes)
	if err != nil {
		return a, fmt.Errorf("webapi: repairs: aggregates: %w", err)
	}
	return a, nil
}

// countRecentSnapshots is the immutable-snapshot tally for the window —
// collection activity on the org's enabled sources.
