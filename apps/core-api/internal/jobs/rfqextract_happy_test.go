package jobs_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/tenantdb"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// TestRfqExtractHappyPath: RFQ → valid extraction above the gate → PRICING
// + payload + confidence + rfq_fetch_rates enqueued transactionally + audit.
func TestRfqExtractHappyPath(t *testing.T) {
	cases := []struct {
		name               string
		version            string
		allowDevReferences bool
	}{
		{name: "official", version: "2026-11-10"},
		{name: "synthetic demo", version: "dev-synthetic-v1", allowDevReferences: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runExtractHappyPath(t, tc.version, tc.allowDevReferences)
		})
	}
}

func runExtractHappyPath(t *testing.T, version string, allowDevReferences bool) {
	t.Helper()
	db := testenv.Open(t)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "extract-happy")
	rfqID := seedRfq(t, db, org, "ext-happy", "PARSING", "please quote 2x40HQ Santos->Hamburg", "")
	engine := &fakeAIEngine{classify: classifyResult("RFQ"), extract: validExtractionForVersion(t, 0.9, version)}
	worker := newExtractRig(t, db, engine, platform.NewFakeStorage())
	worker.AllowDevReferences = allowDevReferences
	require.NoError(t, worker.Work(context.Background(), extractJob(org, uuid.New(), rfqID, 0)))
	assertExtractHappyPath(t, db, org, rfqID, engine, version)
}

func assertExtractHappyPath(t *testing.T, db *tenantdb.DB, org, rfqID uuid.UUID, engine *fakeAIEngine, version string) {
	t.Helper()
	r := loadExtractRfq(t, db, org, rfqID)
	assert.Equal(t, "PRICING", r.Status)
	assert.Equal(t, "RFQ", r.Kind)
	assert.Nil(t, r.ReviewReason)
	require.NotNil(t, r.Payload, "validated payload must persist")
	var provenance struct {
		ReferenceDatasetVersion string `json:"reference_dataset_version"`
	}
	require.NoError(t, json.Unmarshal(r.Payload, &provenance))
	assert.Equal(t, version, provenance.ReferenceDatasetVersion)
	require.NotNil(t, r.Confidence)
	assert.InDelta(t, 0.9, *r.Confidence, 0.001)
	assert.Equal(t, 1, countRateJobs(t, db, org, rfqID), "rfq_fetch_rates must be enqueued")
	assert.Equal(t, 1, countAudit(t, db, org, "rfq.extracted"))
	assert.Equal(t, 1, engine.classifyCalls)
	assert.Equal(t, 1, engine.extractCalls)
}
