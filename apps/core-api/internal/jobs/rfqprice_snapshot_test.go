package jobs

// White-box unit tests for the extracted_rates_json v1 strict decoder
// (spec 2026-11-30-extracted-rates-json-v1): every contract violation
// rejects the whole snapshot deterministically — never a partial feed.

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapUUID is the fixed snapshot pin decode tests attach/assert on.
var snapUUID = uuid.MustParse("33333333-3333-3333-3333-333333333333")

// validRatesDoc is the approved v1 envelope: one fully-bounded row plus
// one unbounded-minimums row, exercising both decode branches.
const validRatesDoc = `{
	"schema_version": "1",
	"kind": "terminal_storage_bands",
	"rates": [
		{
			"location": "BRSSZ",
			"cif_min": "100000.00",
			"cif_max": "200000.00",
			"weight_min_kg": "5000.000",
			"volume_min_m3": "12.500",
			"period_days": 5,
			"amount": "1400.0000",
			"currency": "BRL"
		},
		{
			"location": "brssz",
			"cif_min": "200000.00",
			"cif_max": "9999999.00",
			"weight_min_kg": null,
			"volume_min_m3": null,
			"period_days": 10,
			"amount": "2100.0000",
			"currency": "usd"
		}
	]
}`

// TestDecodeSnapshotBands_Valid: the approved envelope decodes 1:1 into
// FeeBands — snapshot pin attached from the row id (never the JSON),
// decimals-as-strings parsed, null bounds unbounded, location/currency
// normalized like every worker field.
func TestDecodeSnapshotBands_Valid(t *testing.T) {
	bands, err := decodeSnapshotBands(snapUUID, []byte(validRatesDoc))
	require.NoError(t, err)
	require.Len(t, bands, 2)

	b := bands[0]
	assert.Equal(t, snapUUID, b.SnapshotID)
	assert.Equal(t, "BRSSZ", b.Location)
	assert.Equal(t, "100000", b.CIFMin.String())
	assert.Equal(t, "200000", b.CIFMax.String())
	require.NotNil(t, b.WeightMinKg)
	assert.Equal(t, "5000", b.WeightMinKg.String())
	require.NotNil(t, b.VolumeMinM3)
	assert.Equal(t, "12.5", b.VolumeMinM3.String())
	assert.Equal(t, 5, b.PeriodDays)
	assert.Equal(t, "1400", b.Amount.String())
	assert.Equal(t, "BRL", b.Currency)

	b = bands[1]
	assert.Equal(t, "BRSSZ", b.Location, "location normalizes upper")
	assert.Equal(t, "USD", b.Currency, "currency normalizes upper")
	assert.Nil(t, b.WeightMinKg, "null weight bound is unbounded")
	assert.Nil(t, b.VolumeMinM3)
	assert.Equal(t, 10, b.PeriodDays)
}

// TestDecodeSnapshotBands_Rejects: each malformed payload fails the whole
// decode — no panic, no partial bands (decision 2). The cases cover the
// issue's required list: malformed JSON, unknown schema_version, invalid
// currency, negative amounts, cif_min > cif_max.
func TestDecodeSnapshotBands_Rejects(t *testing.T) {
	rate := `"location":"BRSSZ","cif_min":"0","cif_max":"100","weight_min_kg":null,"volume_min_m3":null,"period_days":5,"amount":"100.0000","currency":"BRL"`
	doc := func(body string) string {
		return `{"schema_version":"1","kind":"terminal_storage_bands","rates":[` + body + `]}`
	}
	cases := map[string]string{
		"malformed json":         `{"schema_version":"1","kind":`,
		"not an object":          `[{"schema_version":"1"}]`,
		"schema_version missing": `{"kind":"terminal_storage_bands","rates":[]}`,
		"schema_version unknown": `{"schema_version":"2","kind":"terminal_storage_bands","rates":[]}`,
		"schema_version number":  `{"schema_version":1,"kind":"terminal_storage_bands","rates":[]}`,
		"kind unknown":           `{"schema_version":"1","kind":"thc_fees","rates":[]}`,
		"rates missing":          `{"schema_version":"1","kind":"terminal_storage_bands"}`,
		"rates null":             `{"schema_version":"1","kind":"terminal_storage_bands","rates":null}`,
		"rates not array":        `{"schema_version":"1","kind":"terminal_storage_bands","rates":"x"}`,
		"location empty":         doc(`{` + rate + `,"location":""}`),
		"location not locode":    doc(`{` + rate + `,"location":"the port of santos"}`),
		"currency short":         doc(`{` + rate + `,"currency":"BR"}`),
		"currency numeric":       doc(`{` + rate + `,"currency":"BR1"}`),
		"amount negative":        doc(`{` + rate + `,"amount":"-1400.0000"}`),
		"amount not decimal":     doc(`{` + rate + `,"amount":"soon"}`),
		"amount json number":     `{"schema_version":"1","kind":"terminal_storage_bands","rates":[{"location":"BRSSZ","cif_min":"0","cif_max":"100","period_days":5,"amount":1400.0,"currency":"BRL"}]}`,
		"period_days as string":  `{"schema_version":"1","kind":"terminal_storage_bands","rates":[{"location":"BRSSZ","cif_min":"0","cif_max":"100","period_days":"5","amount":"1","currency":"BRL"}]}`,
		"cif_min above cif_max":  doc(`{` + rate + `,"cif_min":"200","cif_max":"100"}`),
		"cif_min negative":       doc(`{` + rate + `,"cif_min":"-1"}`),
		"cif_min missing":        doc(`{"location":"BRSSZ","cif_max":"100","period_days":5,"amount":"1","currency":"BRL"}`),
		"period_days zero":       doc(`{` + rate + `,"period_days":0}`),
		"period_days negative":   doc(`{` + rate + `,"period_days":-3}`),
		"weight_min negative":    doc(`{` + rate + `,"weight_min_kg":"-5"}`),
		"volume_min not decimal": doc(`{` + rate + `,"volume_min_m3":"lots"}`),
		"one bad row of two":     doc(`{` + rate + `},{"location":"BRRIO","cif_min":"0","cif_max":"1","period_days":5,"amount":"x","currency":"BRL"}`),
	}
	for name, raw := range cases {
		bands, err := decodeSnapshotBands(snapUUID, []byte(raw))
		assert.Error(t, err, name)
		assert.Nil(t, bands, name)
	}
}

// TestDecodeSnapshotBands_WholeSnapshotRule: one bad row poisons the
// whole payload — the decoder never returns a partial set (the engine
// must see all-or-nothing per snapshot).
func TestDecodeSnapshotBands_WholeSnapshotRule(t *testing.T) {
	raw := `{"schema_version":"1","kind":"terminal_storage_bands","rates":[
		{"location":"BRSSZ","cif_min":"0","cif_max":"100","period_days":5,"amount":"100.0000","currency":"BRL"},
		{"location":"BRRIO","cif_min":"0","cif_max":"100","period_days":5,"amount":"-1","currency":"BRL"}
	]}`
	bands, err := decodeSnapshotBands(snapUUID, []byte(raw))
	require.Error(t, err)
	assert.Nil(t, bands, "the valid row must not survive its sibling's failure")
	assert.Contains(t, err.Error(), "rate 1")
}

// TestDecodeSnapshotBands_ExtensionFieldsIgnored: per-kind extension
// keys are forward-compatible — the decoder reads contracted members
// only, so adding a field never forces a schema_version bump.
func TestDecodeSnapshotBands_ExtensionFieldsIgnored(t *testing.T) {
	raw := `{"schema_version":"1","kind":"terminal_storage_bands","free_days":7,"rates":[
		{"location":"BRSSZ","cif_min":"0","cif_max":"100","period_days":5,"amount":"100.0000","currency":"BRL","thc_per_box":"350.00"}
	]}`
	bands, err := decodeSnapshotBands(snapUUID, []byte(raw))
	require.NoError(t, err)
	assert.Len(t, bands, 1)
}

// TestDecodeSnapshotBands_EmptyRates: an empty array is a valid,
// contribution-free snapshot — a connector that scraped an empty table.
func TestDecodeSnapshotBands_EmptyRates(t *testing.T) {
	bands, err := decodeSnapshotBands(snapUUID,
		[]byte(`{"schema_version":"1","kind":"terminal_storage_bands","rates":[]}`))
	require.NoError(t, err)
	assert.Empty(t, bands)
}

// TestDecodeSnapshotBands_NilSnapshotRejected: the pin is required — a
// decode can never mint an anonymous band (rule 9 provenance).
func TestDecodeSnapshotBands_NilSnapshotRejected(t *testing.T) {
	raw := `{"schema_version":"1","kind":"terminal_storage_bands","rates":[
		{"location":"BRSSZ","cif_min":"0","cif_max":"100","period_days":5,"amount":"100.0000","currency":"BRL"}
	]}`
	_, err := decodeSnapshotBands(uuid.Nil, []byte(raw))
	require.Error(t, err)
}
