package aiengine_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
)

func minimalExtraction(t *testing.T, datasetVersion string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"contract_version": "1.0.0",
		"classification": map[string]any{
			"label":         "RFQ",
			"probabilities": map[string]any{"RFQ": 1, "TARIFF_UPDATE": 0, "OTHER": 0},
		},
		"fields":                    map[string]any{},
		"reference_dataset_version": datasetVersion,
		"model_info": map[string]any{
			"extractor_model": "test/extractor",
			"auditor_model":   "test/auditor",
		},
	})
	require.NoError(t, err)
	return raw
}

func TestValidateExtractionReferenceDatasetGate(t *testing.T) {
	cases := []struct {
		name    string
		version string
		allow   bool
		wantErr bool
	}{
		{"official without dev references", "2026-11-10", false, false},
		{"official with dev references", "2026-11-10", true, false},
		{"synthetic without dev references", "dev-synthetic-v1", false, true},
		{"synthetic with dev references", "dev-synthetic-v1", true, false},
		{"unknown with dev references", "arbitrary-version", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			report, err := aiengine.ValidateExtraction(minimalExtraction(t, tc.version), tc.allow)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "reference_dataset_version")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "RFQ", report.ClassificationLabel)
		})
	}
}
