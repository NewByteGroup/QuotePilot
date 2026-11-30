package jobs

// rfqprice_snapshot.go — S3b's public-snapshot side: the strict
// extracted_rates_json v1 decoder and the candidate loader the worker
// feeds Input.Snapshots with (spec 2026-11-30-extracted-rates-json-v1,
// issue #100). The write path stays schema-agnostic; every rule below
// lives at read time.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/shopspring/decimal"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// snapshotFreshnessDays is the terminal-table max age (RFC-003 §5): a
// snapshot older than this contributes no bands.
const snapshotFreshnessDays = 30

// snapshotSchemaV1 and snapshotKindBands are the envelope discriminators
// the v1 decoder accepts — anything else is a deterministic rejection,
// never a silent guess.
const (
	snapshotSchemaV1  = "1"
	snapshotKindBands = "terminal_storage_bands"
)

// snapshotRow is one selected candidate: the snapshot id (the pin the
// bands and quote lines carry — never inside the JSON), its connector
// (for the rejection audit) and the raw envelope.
type snapshotRow struct {
	id          uuid.UUID
	connectorID uuid.UUID
	rates       []byte
}

// loadSnapshotCandidates picks the newest snapshot per connector that
// declares the destination location — HEALTHY connectors only, inside
// the 30-day freshness window on coalesce(scraped_at, created_at)
// (spec 2026-11-30 decision 1). Location candidacy is declared coverage:
// the rates array must contain a row whose normalized location equals
// locode; the typeof guard keeps a non-array "rates" from erroring the
// query (schema-agnostic write path). qp_app holds SELECT on Layer C —
// no tenant table is touched, so RLS does not apply here.
func loadSnapshotCandidates(ctx context.Context, tx pgx.Tx, locode string, since time.Time) ([]snapshotRow, error) {
	rows, err := tx.Query(ctx, `
		SELECT DISTINCT ON (s.connector_id)
		       s.id, s.connector_id, s.extracted_rates_json::text
		FROM app.public_snapshots AS s
		JOIN app.connectors AS c ON c.id = s.connector_id
		WHERE c.status = 'HEALTHY'
		  AND coalesce(s.scraped_at, s.created_at) >= $1::timestamptz
		  AND jsonb_typeof(s.extracted_rates_json -> 'rates') = 'array'
		  AND EXISTS (
		      SELECT 1
		      FROM jsonb_array_elements(s.extracted_rates_json -> 'rates') AS r
		      WHERE upper(btrim(r ->> 'location')) = $2
		  )
		ORDER BY s.connector_id,
		         coalesce(s.scraped_at, s.created_at) DESC, s.id DESC`,
		since.Format(time.RFC3339), locode)
	if err != nil {
		return nil, err
	}
	out := make([]snapshotRow, 0)
	for rows.Next() {
		var r snapshotRow
		if err := rows.Scan(&r.id, &r.connectorID, &r.rates); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// loadTerminalBands selects the destination's snapshot candidates and
// strict-decodes each into Input.Snapshots. A selected snapshot that
// fails the contract contributes nothing — its rejection is audited
// (rfq.snapshot_rejected) so the deterministic MISSING_TERMINAL_BAND the
// engine then emits is never silent (spec 2026-11-30 decision 2).
func (w *RfqPriceWorker) loadTerminalBands(ctx context.Context, tx pgx.Tx, args PriceArgs, rfqID uuid.UUID, locode string) ([]pricing.FeeBand, error) {
	rows, err := loadSnapshotCandidates(ctx, tx, locode,
		w.clock().AddDate(0, 0, -snapshotFreshnessDays))
	if err != nil {
		return nil, err
	}
	var bands []pricing.FeeBand
	for _, r := range rows {
		decoded, err := decodeSnapshotBands(r.id, r.rates)
		if err != nil {
			if aerr := w.audit(ctx, tx, args, rfqID, "rfq.snapshot_rejected", map[string]any{
				"snapshot_id":  r.id.String(),
				"connector_id": r.connectorID.String(),
				"error":        err.Error(),
			}); aerr != nil {
				return nil, aerr
			}
			continue
		}
		bands = append(bands, decoded...)
	}
	return bands, nil
}

// ---------------------------------------------------------------------------
// Strict decoder — extracted_rates_json v1 -> []pricing.FeeBand
// ---------------------------------------------------------------------------

// snapshotDoc is the versioned envelope; snapshotRate is one
// terminal_storage_bands row. Money and cargo bounds are decimal STRINGS
// (null = unbounded), period_days a JSON integer — a JSON number on any
// string field fails the decode, which is the point.
type snapshotDoc struct {
	SchemaVersion string         `json:"schema_version"`
	Kind          string         `json:"kind"`
	Rates         []snapshotRate `json:"rates"`
}

type snapshotRate struct {
	Location    string  `json:"location"`
	CIFMin      string  `json:"cif_min"`
	CIFMax      string  `json:"cif_max"`
	WeightMinKg *string `json:"weight_min_kg"`
	VolumeMinM3 *string `json:"volume_min_m3"`
	PeriodDays  int     `json:"period_days"`
	Amount      string  `json:"amount"`
	Currency    string  `json:"currency"`
}

// decodeSnapshotBands strict-decodes one extracted_rates_json payload
// into FeeBands pinned to snapshotID. Whole-payload semantics: ANY
// envelope or row failure rejects the entire snapshot — a partial feed
// is never priced (spec 2026-11-30 decision 2). Unknown row keys are
// ignored so per-kind extension fields stay forward-compatible.
func decodeSnapshotBands(snapshotID uuid.UUID, raw []byte) ([]pricing.FeeBand, error) {
	var doc snapshotDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("snapshot %s: malformed json: %w", snapshotID, err)
	}
	if doc.SchemaVersion != snapshotSchemaV1 {
		return nil, fmt.Errorf("snapshot %s: unknown schema_version %q", snapshotID, doc.SchemaVersion)
	}
	if doc.Kind != snapshotKindBands {
		return nil, fmt.Errorf("snapshot %s: unknown kind %q", snapshotID, doc.Kind)
	}
	if doc.Rates == nil {
		return nil, fmt.Errorf("snapshot %s: rates array required", snapshotID)
	}
	bands := make([]pricing.FeeBand, 0, len(doc.Rates))
	for i, r := range doc.Rates {
		b, err := toFeeBand(snapshotID, r)
		if err != nil {
			return nil, fmt.Errorf("snapshot %s: rate %d: %w", snapshotID, i, err)
		}
		bands = append(bands, b)
	}
	return bands, nil
}

// toFeeBand maps one contract row onto the engine's FeeBand, attaching
// the snapshot pin and enforcing the row domains the contract fixes via
// parseRateRow: normalized LOCODE/currency shapes, ordered non-negative
// CIF range, non-negative optional bounds, positive period, non-negative
// amount.
func toFeeBand(snapshotID uuid.UUID, r snapshotRate) (pricing.FeeBand, error) {
	b, err := parseRateRow(r)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	b.SnapshotID = snapshotID
	if b.SnapshotID == uuid.Nil {
		return pricing.FeeBand{}, errors.New("snapshot id required")
	}
	return b, nil
}

// parseRateRow decodes one contract row's fields into a FeeBand minus the
// snapshot pin — the shared validator connector.run's output gate runs
// (issue #102: a rate row must satisfy exactly these domains BEFORE the
// snapshot exists to pin, so ingest and read can never drift apart). The
// pin check itself stays in toFeeBand, the only caller that has one.
func parseRateRow(r snapshotRate) (pricing.FeeBand, error) {
	loc := strings.ToUpper(strings.TrimSpace(r.Location))
	if !locodePattern.MatchString(loc) {
		return pricing.FeeBand{}, fmt.Errorf("location %q: expected Locode [A-Z]{2}[A-Z0-9]{3}", r.Location)
	}
	cur := strings.ToUpper(strings.TrimSpace(r.Currency))
	if !currencyPattern.MatchString(cur) {
		return pricing.FeeBand{}, fmt.Errorf("currency %q: expected Iso4217Currency [A-Z]{3}", r.Currency)
	}
	min, err := bandDecimal("cif_min", r.CIFMin)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	max, err := bandDecimal("cif_max", r.CIFMax)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	amount, err := bandDecimal("amount", r.Amount)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	weight, err := bandBound("weight_min_kg", r.WeightMinKg)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	volume, err := bandBound("volume_min_m3", r.VolumeMinM3)
	if err != nil {
		return pricing.FeeBand{}, err
	}
	b := pricing.FeeBand{
		Location:    loc,
		CIFMin:      min,
		CIFMax:      max,
		WeightMinKg: weight,
		VolumeMinM3: volume,
		PeriodDays:  r.PeriodDays,
		Amount:      amount,
		Currency:    cur,
	}
	if err := checkBandNumbers(b); err != nil {
		return pricing.FeeBand{}, err
	}
	return b, nil
}

// bandDecimal parses a required DecimalString — absent or non-decimal is
// a contract violation, not a zero.
func bandDecimal(field, raw string) (decimal.Decimal, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return decimal.Zero, fmt.Errorf("%s required", field)
	}
	v, err := decimal.NewFromString(s)
	if err != nil {
		return decimal.Zero, fmt.Errorf("%s %q: expected DecimalString", field, raw)
	}
	return v, nil
}

// bandBound parses an optional DecimalString bound; nil = unbounded.
func bandBound(field string, raw *string) (*decimal.Decimal, error) {
	if raw == nil {
		return nil, nil
	}
	v, err := bandDecimal(field, *raw)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// checkBandNumbers mirrors FeeBand.validate's numeric domains at the
// contract boundary — the engine re-checks the same rules on untrusted
// input, so the two checks never drift apart (the decoder's copy exists
// because pricing keeps its validator unexported). The snapshot-pin rule
// is deliberately absent: connector.run validates rows that have no
// snapshot id yet (issue #102).
func checkBandNumbers(b pricing.FeeBand) error {
	switch {
	case b.Amount.IsNegative() || b.CIFMin.IsNegative() || b.CIFMax.IsNegative():
		return fmt.Errorf("negative band field: cif [%s,%s] amount %s", b.CIFMin, b.CIFMax, b.Amount)
	case b.CIFMin.GreaterThan(b.CIFMax):
		return fmt.Errorf("cif_min %s above cif_max %s", b.CIFMin, b.CIFMax)
	case b.PeriodDays <= 0:
		return fmt.Errorf("non-positive period days %d", b.PeriodDays)
	case b.WeightMinKg != nil && b.WeightMinKg.IsNegative():
		return fmt.Errorf("negative weight min %s", *b.WeightMinKg)
	case b.VolumeMinM3 != nil && b.VolumeMinM3.IsNegative():
		return fmt.Errorf("negative volume min %s", *b.VolumeMinM3)
	}
	return nil
}
