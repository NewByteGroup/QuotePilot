package jobs

// connectorrun_store.go — the pgx bindings behind connector.run's seams
// (issue #102). Two roles, two callers:
//
//   - pgxConnectorCatalog rides the qp_app pool: Layer C is SELECT-only
//     and platform-global, so plain SELECTs against app.connectors are
//     the whole read surface;
//   - pgxConnectorPlatform rides the qp_admin pool: it is the ONLY role
//     holding EXECUTE on the platform_* write functions, and the
//     snapshot insert plus the status walk must commit together, so the
//     seam is a transaction — InConnectorTx opens it, pgxConnectorWriter
//     issues the SELECT app.platform_* calls inside it.
//
// The void-returning function runs through the SELECT 1 FROM wrapper
// (set_user_password's precedent) so the seams never name pgconn.

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// connectorBeginner is the pool slice pgxConnectorPlatform needs: a
// Querier that can also open transactions (*pgxpool.Pool satisfies it;
// the interface keeps jobs off the pool type).
type connectorBeginner interface {
	platform.Querier
	Begin(context.Context) (pgx.Tx, error)
}

// pgxConnectorCatalog is ConnectorCatalog over qp_app's pool.
type pgxConnectorCatalog struct {
	q platform.Querier
}

// NewConnectorCatalog binds the read seam to the qp_app pool.
//
//	cat := jobs.NewConnectorCatalog(db.Pool())
func NewConnectorCatalog(q platform.Querier) ConnectorCatalog {
	return pgxConnectorCatalog{q: q}
}

// Connector loads one registry row by id; a miss is found=false.
func (c pgxConnectorCatalog) Connector(ctx context.Context, id uuid.UUID) (ConnectorRow, bool, error) {
	var row ConnectorRow
	err := c.q.QueryRow(ctx,
		`SELECT id, slug, status::text, target_url FROM app.connectors WHERE id = $1`, id).
		Scan(&row.ID, &row.Slug, &row.Status, &row.TargetURL)
	if err != nil {
		if err == pgx.ErrNoRows {
			return ConnectorRow{}, false, nil
		}
		return ConnectorRow{}, false, fmt.Errorf("jobs: connector_run: select connector: %w", err)
	}
	return row, true, nil
}

// RunnableConnectors lists every status the provisioned functions can
// still move — the scheduler's fan-out set.
func (c pgxConnectorCatalog) RunnableConnectors(ctx context.Context) ([]ConnectorRow, error) {
	rows, err := c.q.Query(ctx,
		`SELECT id, slug, status::text, target_url
		 FROM app.connectors
		 WHERE status IN ('HEALTHY', 'DEGRADED', 'HEALING')
		 ORDER BY slug`)
	if err != nil {
		return nil, fmt.Errorf("jobs: connector_schedule: list connectors: %w", err)
	}
	defer rows.Close()
	out := []ConnectorRow{}
	for rows.Next() {
		var row ConnectorRow
		if err := rows.Scan(&row.ID, &row.Slug, &row.Status, &row.TargetURL); err != nil {
			return nil, fmt.Errorf("jobs: connector_schedule: scan connector: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("jobs: connector_schedule: connector rows: %w", err)
	}
	return out, nil
}

// pgxConnectorPlatform is ConnectorPlatform over the qp_admin pool —
// the only role the platform_* write functions grant EXECUTE to.
type pgxConnectorPlatform struct {
	pool connectorBeginner
}

// NewConnectorPlatform binds the write seam to the qp_admin pool.
//
//	platform := jobs.NewConnectorPlatform(admin.Pool())
func NewConnectorPlatform(pool connectorBeginner) ConnectorPlatform {
	return pgxConnectorPlatform{pool: pool}
}

// InConnectorTx runs fn inside one qp_admin transaction — the snapshot
// row and the status walk commit or roll back together (the
// tenantdb.tenantTx idiom: unconditional rollback on a cancel-free
// context, ErrTxClosed after a successful Commit).
func (p pgxConnectorPlatform) InConnectorTx(ctx context.Context, fn func(ctx context.Context, w ConnectorWriter) error) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("jobs: connector_run: begin admin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(ctx, pgxConnectorWriter{q: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// pgxConnectorWriter issues the provisioned-function calls inside the
// open admin transaction.
type pgxConnectorWriter struct {
	q platform.Querier
}

// InsertPublicSnapshot calls app.platform_insert_public_snapshot — the
// only path past the immutability trigger — and returns the new
// snapshot id.
func (w pgxConnectorWriter) InsertPublicSnapshot(ctx context.Context, p PublicSnapshotInsert) (uuid.UUID, error) {
	var id uuid.UUID
	err := w.q.QueryRow(ctx,
		`SELECT app.platform_insert_public_snapshot($1, $2, $3, $4, $5, $6::jsonb, $7, $8::jsonb, $9)`,
		p.ConnectorSlug, p.ParserVersion, p.SourceURL, p.RawMarkdownHash, p.StorageKey,
		string(p.ExtractedRates), p.ConfidenceScore, string(p.CheckResults), p.ScrapedAt).
		Scan(&id)
	if err != nil {
		return uuid.Nil, fmt.Errorf("jobs: connector_run: platform_insert_public_snapshot %s: %w", p.ConnectorSlug, err)
	}
	return id, nil
}

// UpdateConnectorStatus calls app.platform_update_connector_status; the
// function itself refuses any edge outside HEALTHY -> DEGRADED ->
// HEALING -> HEALTHY, so the caller walks only the legal transitions.
// The SELECT 1 FROM wrapper gives the void function a scannable row —
// set_user_password's precedent — so a refused edge's RAISE surfaces at
// Scan, never silently.
func (w pgxConnectorWriter) UpdateConnectorStatus(ctx context.Context, slug, status string, score decimal.Decimal) error {
	var one int
	err := w.q.QueryRow(ctx,
		`SELECT 1 FROM app.platform_update_connector_status($1, $2::app.connector_status, $3)`,
		slug, status, score).Scan(&one)
	if err != nil {
		return fmt.Errorf("jobs: connector_run: platform_update_connector_status %s -> %s: %w", slug, status, err)
	}
	return nil
}
