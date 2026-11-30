package aiengine_test

// Unit tests for the provisional HTTP adapter: endpoints, auth header,
// request shapes and the transient/violation error classification the S2
// worker's retry budget depends on (spec section 3).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/aiengine"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/carrier"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/pricing"
)

// fakeEngineServer records the request (method, path, auth headers,
// decoded body) and replies with a canned status + JSON body.
type fakeEngineServer struct {
	*httptest.Server
	lastPath       string
	lastEscaped    string
	lastServiceKey string
	lastAuthz      string
	lastBody       map[string]any
	status         int
	resp           any
	rawResp        string
}

func newFakeEngine(t *testing.T, status int, resp any) *fakeEngineServer {
	t.Helper()
	f := &fakeEngineServer{status: status, resp: resp}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.lastPath = r.URL.Path
		f.lastEscaped = r.URL.EscapedPath()
		f.lastServiceKey = r.Header.Get("X-Internal-Service-Key")
		f.lastAuthz = r.Header.Get("Authorization")
		f.lastBody = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&f.lastBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(f.status)
		if f.rawResp != "" {
			_, _ = w.Write([]byte(f.rawResp))
			return
		}
		_ = json.NewEncoder(w).Encode(f.resp)
	}))
	t.Cleanup(f.Close)
	return f
}

func newClient(srv *fakeEngineServer) *aiengine.HTTPClient {
	return aiengine.NewHTTPClient(srv.URL, "test-token")
}

func TestHTTPClassify(t *testing.T) {
	srv := newFakeEngine(t, 200, map[string]any{
		"label":         "RFQ",
		"probabilities": map[string]any{"RFQ": 0.9, "TARIFF_UPDATE": 0.05, "OTHER": 0.05},
		"model":         "jev-1",
	})
	c := newClient(srv)
	res, err := c.Classify(context.Background(), aiengine.ClassifyRequest{
		CorrelationID: uuid.New(), Subject: "RFQ 2x40HQ", Sender: "a@b.c",
		BodyText:        "please quote",
		AttachmentMetas: []aiengine.AttachmentMeta{{Filename: "a.pdf", ContentType: "application/pdf"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "RFQ", res.Label)
	assert.Equal(t, "/v1/classify", srv.lastPath)
	assert.Equal(t, "test-token", srv.lastServiceKey,
		"auth travels as X-Internal-Service-Key (ADR-005 §10)")
	assert.Empty(t, srv.lastAuthz, "no Authorization header is sent")
	assert.Equal(t, "a@b.c", srv.lastBody["sender"])
	_, hasHTML := srv.lastBody["body_html"]
	assert.False(t, hasHTML, "the contract carries no body_html — core converts before sending")
	metas, _ := srv.lastBody["attachment_metas"].([]any)
	require.Len(t, metas, 1)
	assert.Equal(t, "a.pdf", metas[0].(map[string]any)["filename"])
}

// TestHTTPClassifyProbabilitiesValidated: the adapter validates the
// probabilities before handing the result up — a missing key or an
// out-of-range value is a contract violation, never a routing decision.
func TestHTTPClassifyProbabilitiesValidated(t *testing.T) {
	cases := map[string]map[string]any{
		"missing_key":       {"label": "RFQ", "probabilities": map[string]any{"RFQ": 0.9, "OTHER": 0.1}},
		"out_of_range":      {"label": "RFQ", "probabilities": map[string]any{"RFQ": 1.5, "TARIFF_UPDATE": 0.0, "OTHER": 0.0}},
		"nil_probabilities": {"label": "RFQ"},
	}
	for name, resp := range cases {
		srv := newFakeEngine(t, 200, resp)
		c := newClient(srv)
		_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
		require.Error(t, err, name)
		assert.True(t, aiengine.IsContractViolation(err), "%s must be a contract violation", name)
		assert.False(t, aiengine.IsTransient(err), "%s must not retry forever", name)
	}
}

// TestHTTPExtract: the wire shape carries {filename, markdown} objects —
// the real filename is what evidence cites — plus the classification the
// engine echoes in the ExtractionResult.
func TestHTTPExtract(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `{"contract_version":"1.0.0","fields":{}}`
	c := newClient(srv)
	raw, err := c.Extract(context.Background(), aiengine.ExtractRequest{
		CorrelationID: uuid.New(), Subject: "s", Sender: "a@b.c",
		ParsedMarkdowns: []aiengine.ParsedMarkdown{{Filename: "rates.xlsx", Markdown: "# md"}},
		Classification: aiengine.ClassifyResult{
			Label:         "RFQ",
			Probabilities: map[string]float64{"RFQ": 0.9, "TARIFF_UPDATE": 0.05, "OTHER": 0.05},
			Model:         "jev-1",
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "/v1/extract", srv.lastPath)
	assert.JSONEq(t, `{"contract_version":"1.0.0","fields":{}}`, string(raw))
	mds, _ := srv.lastBody["parsed_markdown"].([]any)
	require.Len(t, mds, 1)
	assert.Equal(t, "rates.xlsx", mds[0].(map[string]any)["filename"])
	assert.Equal(t, "# md", mds[0].(map[string]any)["markdown"])
	cls, _ := srv.lastBody["classification"].(map[string]any)
	require.NotNil(t, cls, "the extract request must carry the classify result")
	assert.Equal(t, "RFQ", cls["label"])
	assert.Equal(t, "jev-1", cls["model"])
	_, hasHTML := srv.lastBody["body_html"]
	assert.False(t, hasHTML)
}

func TestHTTPParseAttachment(t *testing.T) {
	srv := newFakeEngine(t, 200, map[string]any{"parsed_markdown": "# table"})
	c := newClient(srv)
	md, err := c.ParseAttachment(context.Background(), aiengine.ParseAttachmentRequest{
		CorrelationID: uuid.New(), Filename: "a.pdf", ContentType: "application/pdf",
		Bytes: []byte("PDF-DATA"),
	})
	require.NoError(t, err)
	assert.Equal(t, "# table", md)
	assert.Equal(t, "/v1/attachments/parse", srv.lastPath)
	assert.Equal(t, base64.StdEncoding.EncodeToString([]byte("PDF-DATA")), srv.lastBody["bytes_b64"])
}

// TestHTTPSearchCarrierOffer: the S3a wire shape — correlation_id plus
// the normalized request, auth header, the raw offer handed back
// unvalidated (caller bounds it, rule 6), and a null offer decoded as
// the no-offer shape.
func TestHTTPSearchCarrierOffer(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	wire, err := os.ReadFile("../../../../packages/contracts/fixtures/carrier_offer_response.json")
	require.NoError(t, err)
	srv.rawResp = string(wire)
	c := newClient(srv)
	res, err := c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{
		CorrelationID: uuid.New(), OriginLOCODE: "CNSHA", DestLOCODE: "BRSSZ",
		EquipmentOrUnit: "40HC", Quantity: 2, ReadyDate: "2026-03-15",
	})
	require.NoError(t, err)
	assert.Equal(t, "/v1/carrier-offers/search", srv.lastPath)
	assert.Equal(t, "test-token", srv.lastServiceKey)
	assert.Equal(t, "CNSHA", srv.lastBody["origin_locode"])
	assert.Equal(t, float64(2), srv.lastBody["quantity"])
	assert.Equal(t, "2026-03-15", srv.lastBody["ready_date"])
	_, hasOrg := srv.lastBody["organization_id"]
	assert.False(t, hasOrg, "organization_id never crosses the wire (rule 2)")
	require.NotNil(t, res.OfferReference)
	assert.Equal(t, "CMA-123", *res.OfferReference)

	// The shared fixture doubles as the sanity-bounds contract: the
	// decimal-string amount must survive decoding without precision loss.
	payload, err := carrier.ValidateOffer(res.Offer)
	require.NoError(t, err)
	assert.Equal(t, pricing.OfferAmountPerContainer, payload.AmountBasis)
	assert.Equal(t, "CMA_CGM", payload.Carrier)
	require.Len(t, payload.Charges, 1)
	assert.Equal(t, "900.1234567890123456789", payload.Charges[0].Amount.String())
	assert.Equal(t, "USD", payload.Charges[0].Currency)
	assert.False(t, payload.ExpiresAt.IsZero())

	// The wire really carries a JSON string amount, not a number.
	var raw struct {
		Charges []struct {
			Amount string `json:"amount"`
		} `json:"charges"`
	}
	require.NoError(t, json.Unmarshal(res.Offer, &raw))
	require.Len(t, raw.Charges, 1)
	assert.Equal(t, "900.1234567890123456789", raw.Charges[0].Amount)
}

// TestHTTPSearchCarrierOfferNoOffer: the wire's null offer decodes to
// the NO_OFFER shape; an absent offer_reference decodes nil.
func TestHTTPSearchCarrierOfferNoOffer(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `{"offer":null,"offer_reference":null}`
	c := newClient(srv)
	res, err := c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.NoError(t, err)
	assert.Equal(t, "null", string(res.Offer))
	assert.Nil(t, res.OfferReference)
}

// TestHTTPSearchCarrierOfferErrors: the shared taxonomy applies —
// transient statuses retry, a schema-invalid body is a contract
// violation, and the unconfigured stub fails loudly.
func TestHTTPSearchCarrierOfferErrors(t *testing.T) {
	srv := newFakeEngine(t, 503, map[string]any{"error": "x"})
	c := newClient(srv)
	_, err := c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsTransient(err))

	srv = newFakeEngine(t, 200, nil)
	srv.rawResp = `not json`
	c = newClient(srv)
	_, err = c.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err))

	_, err = aiengine.UnconfiguredClient{}.SearchCarrierOffer(context.Background(), aiengine.CarrierOfferSearchRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err),
		"the unconfigured binding fails loudly, never transient")
}

// TestHTTPErrorClassification pins the spec's retry rule per status:
// transient retries, the rest is a contract violation (one retry max).
func TestHTTPErrorClassification(t *testing.T) {
	cases := []struct {
		status    int
		transient bool
	}{
		{408, true}, {425, true}, {429, true}, {500, true}, {503, true},
		{400, false}, {404, false}, {422, false},
	}
	for _, tc := range cases {
		srv := newFakeEngine(t, tc.status, map[string]any{"error": "x"})
		c := newClient(srv)
		_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
		require.Error(t, err, "status %d", tc.status)
		var ee *aiengine.EngineError
		require.True(t, errors.As(err, &ee))
		assert.Equal(t, tc.status, ee.StatusCode)
		assert.Equal(t, tc.transient, aiengine.IsTransient(err),
			"status %d transient classification", tc.status)
	}
}

// TestHTTPTransportErrorIsTransient: a connection-level failure is always
// transient — the retry is exactly what it needs.
func TestHTTPTransportErrorIsTransient(t *testing.T) {
	c := aiengine.NewHTTPClient("http://127.0.0.1:1", "tok")
	_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsTransient(err))
}

// TestHTTPErrorDetailCarriesBody: a non-2xx response's body is kept (up
// to a bound) in the error Detail — a 422's {"detail": ...} is exactly
// what the INVALID_EXTRACTION audit row should record.
func TestHTTPErrorDetailCarriesBody(t *testing.T) {
	srv := newFakeEngine(t, 422, nil)
	srv.rawResp = `{"detail":"body_text exceeds the 16KB limit"}`
	c := newClient(srv)
	_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	var ee *aiengine.EngineError
	require.True(t, errors.As(err, &ee))
	assert.Equal(t, 422, ee.StatusCode)
	assert.Contains(t, ee.Detail, "422", "the HTTP status stays in the detail")
	assert.Contains(t, ee.Detail, "body_text exceeds the 16KB limit",
		"the response body is appended for audit")
}

// TestHTTPErrorDetailBodyBounded: the snippet is bounded — a huge error
// page must not blow up the audit payload or an error string.
func TestHTTPErrorDetailBodyBounded(t *testing.T) {
	srv := newFakeEngine(t, 500, nil)
	srv.rawResp = strings.Repeat("x", 10000)
	c := newClient(srv)
	_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	var ee *aiengine.EngineError
	require.True(t, errors.As(err, &ee))
	assert.Less(t, len(ee.Detail), 1024, "the snippet stays bounded")
}

// TestHTTPInvalidBodyIsViolation: a schema-invalid body is a contract
// violation, never a transient retry.
func TestHTTPInvalidBodyIsViolation(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `not json at all`
	c := newClient(srv)
	_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	assert.False(t, aiengine.IsTransient(err))
	assert.True(t, aiengine.IsContractViolation(err))
}

// TestUnconfiguredClient: without AI_ENGINE_URL every call is a loud,
// non-transient failure — never a retry loop on a missing credential.
func TestUnconfiguredClient(t *testing.T) {
	var c aiengine.Client = aiengine.UnconfiguredClient{}
	_, err := c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	assert.False(t, aiengine.IsTransient(err))
}

// TestHTTPRenderQuote: the S4 wire shape — correlation_id plus the
// quote/branding/org blocks, auth header, no organization_id (rule 2) —
// and the response decoded to bytes only after the %PDF check passes.
func TestHTTPRenderQuote(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `{"pdf_b64":"JVBERi0xLjcK","email_html":"<p>hi</p>"}`
	c := newClient(srv)
	res, err := c.RenderQuote(context.Background(), aiengine.RenderRequest{
		CorrelationID: uuid.New(),
		Quote: aiengine.RenderQuoteData{
			QuoteNumber: "ACME-2026-0042", Version: 1, QuoteDate: "2026-03-15",
			Modal: "FCL", Direction: "IMPORT", Incoterm: "FOB",
			OriginLOCODE: "CNSHA", DestLOCODE: "BRSSZ", EquipmentOrUnit: "40HC",
			Lines:       []aiengine.RenderLine{{Category: "INTL_FREIGHT"}},
			Warnings:    []string{},
			Assumptions: []string{},
			CommercialGroups: []aiengine.RenderCommercialGroup{{
				Group: "INTERNATIONAL_FREIGHT", Currency: "USD",
				SellOriginal: decimal.RequireFromString("1033.03"),
				Lines: []aiengine.RenderCommercialLine{{
					Description:  "Ocean freight",
					SellOriginal: decimal.RequireFromString("1033.03"),
				}},
			}},
		},
		Branding: json.RawMessage(`{"primary_color":"#0047FF"}`),
		Org:      aiengine.RenderOrg{Name: "Acme", FromName: "Acme Ops", ReplyTo: "ops@acme.test"},
	})
	require.NoError(t, err)
	assert.Equal(t, "/v1/render/quote", srv.lastPath)
	assert.Equal(t, "test-token", srv.lastServiceKey)
	assert.Equal(t, []byte("%PDF-1.7\n"), res.PDF, "pdf_b64 is decoded for the caller")
	assert.Equal(t, "<p>hi</p>", res.EmailHTML)
	_, hasOrg := srv.lastBody["organization_id"]
	assert.False(t, hasOrg, "organization_id never crosses the wire (rule 2)")
	quote, _ := srv.lastBody["quote"].(map[string]any)
	require.NotNil(t, quote)
	assert.Equal(t, "ACME-2026-0042", quote["quote_number"])
	assert.Equal(t, "IMPORT", quote["direction"])
	// commercial_groups carry pinned sell amounts — Go decimal marshals
	// as a JSON string, matching the contract's decimal-string shape.
	assert.Equal(t, []any{map[string]any{
		"group":         "INTERNATIONAL_FREIGHT",
		"currency":      "USD",
		"sell_original": "1033.03",
		"lines": []any{map[string]any{
			"description":   "Ocean freight",
			"sell_original": "1033.03",
		}},
	}}, quote["commercial_groups"])
	assert.Equal(t, map[string]any{"primary_color": "#0047FF"}, srv.lastBody["branding"],
		"branding_json travels verbatim")
	org, _ := srv.lastBody["org"].(map[string]any)
	assert.Equal(t, "ops@acme.test", org["reply_to"])
}

// TestHTTPRenderQuotePayloadValidated: the adapter's rule-6 check —
// pdf_b64 that fails base64, magic or the size bound is a contract
// violation, never a stored artifact.
func TestHTTPRenderQuotePayloadValidated(t *testing.T) {
	oversize := base64.StdEncoding.EncodeToString(
		append([]byte("%PDF"), make([]byte, 16<<20)...))
	cases := map[string]string{
		"bad_base64":  `{"pdf_b64":"!!!","email_html":""}`,
		"not_pdf":     `{"pdf_b64":"aGVsbG8=","email_html":""}`,
		"empty_pdf":   `{"pdf_b64":"","email_html":""}`,
		"oversize":    `{"pdf_b64":"` + oversize + `"}`,
		"missing_key": `{"email_html":"<p>x</p>"}`,
	}
	for name, raw := range cases {
		srv := newFakeEngine(t, 200, nil)
		srv.rawResp = raw
		c := newClient(srv)
		_, err := c.RenderQuote(context.Background(), aiengine.RenderRequest{})
		require.Error(t, err, name)
		assert.True(t, aiengine.IsContractViolation(err), "%s must be a contract violation", name)
		assert.False(t, aiengine.IsTransient(err), "%s must not be retried", name)
	}
}

// TestHTTPRenderQuoteRetriesMissingRouteOnly: a 404 is transient for
// render_quote alone — the engine image may still predate the route
// while the deploy rolls out; every other operation classifies 404 as
// the deterministic refusal it is.
func TestHTTPRenderQuoteRetriesMissingRouteOnly(t *testing.T) {
	srv := newFakeEngine(t, 404, map[string]any{"error": "not found"})
	c := newClient(srv)
	_, err := c.RenderQuote(context.Background(), aiengine.RenderRequest{})
	require.Error(t, err)
	var ee *aiengine.EngineError
	require.ErrorAs(t, err, &ee)
	assert.Equal(t, 404, ee.StatusCode)
	assert.True(t, aiengine.IsTransient(err),
		"render_quote 404 retries while the engine rolls out")

	srv = newFakeEngine(t, 422, map[string]any{"error": "invalid"})
	c = newClient(srv)
	_, err = c.RenderQuote(context.Background(), aiengine.RenderRequest{})
	require.Error(t, err)
	assert.False(t, aiengine.IsTransient(err), "a real 422 refusal is not transient")

	srv = newFakeEngine(t, 404, map[string]any{"error": "not found"})
	c = newClient(srv)
	_, err = c.Classify(context.Background(), aiengine.ClassifyRequest{})
	require.Error(t, err)
	assert.False(t, aiengine.IsTransient(err),
		"404 stays deterministic for every other operation")
}

// TestHTTPRenderQuoteErrors: the shared taxonomy applies — transient
// statuses retry, a schema-invalid body violates the contract, and the
// unconfigured stub fails loudly.
func TestHTTPRenderQuoteErrors(t *testing.T) {
	srv := newFakeEngine(t, 503, map[string]any{"error": "x"})
	c := newClient(srv)
	_, err := c.RenderQuote(context.Background(), aiengine.RenderRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsTransient(err))

	srv = newFakeEngine(t, 200, nil)
	srv.rawResp = `not json`
	c = newClient(srv)
	_, err = c.RenderQuote(context.Background(), aiengine.RenderRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err))

	_, err = aiengine.UnconfiguredClient{}.RenderQuote(context.Background(), aiengine.RenderRequest{})
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err),
		"the unconfigured binding fails loudly, never transient")
}

// TestHTTPRunConnector: the RFC-003 §3 wire — POST to
// /connectors/{slug}/run with the force flag body and the output decoded
// raw for the worker's hard-check gate (issue #102). No tenant context
// crosses: the slug in the path is the whole request identity.
func TestHTTPRunConnector(t *testing.T) {
	srv := newFakeEngine(t, 200, nil)
	srv.rawResp = `{
		"connector_slug":"santos_terminal","parser_version":"1.2.0",
		"source_url":"https://example.com/rates","fetched_at":"2026-06-01T12:00:00Z",
		"source_content_hash":"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"raw_content":"dGVzdA==","schema_version":"1","kind":"terminal_storage_bands",
		"rates":[{"location":"BRSSZ","cif_min":"0","cif_max":"1000","period_days":7,"amount":"150","currency":"USD"}],
		"diagnostics":{"rows_found":1,"columns_seen":["loc","rate"],"structure_signature":"t-1","notes":[]}
	}`
	c := newClient(srv)
	out, err := c.RunConnector(context.Background(), "santos_terminal")
	require.NoError(t, err)
	assert.Equal(t, "/connectors/santos_terminal/run", srv.lastPath)
	assert.Equal(t, "test-token", srv.lastServiceKey)
	assert.Equal(t, false, srv.lastBody["force"], "scheduled cadence sends force=false")
	assert.Equal(t, "santos_terminal", out.ConnectorSlug)
	assert.Equal(t, "1", out.SchemaVersion, "the string discriminator, not a number")
	assert.JSONEq(t, `[{"location":"BRSSZ","cif_min":"0","cif_max":"1000","period_days":7,"amount":"150","currency":"USD"}]`,
		string(out.Rates), "rates stays verbatim for the worker's envelope")
	assert.Equal(t, 1, out.Diagnostics.RowsFound)
}

// TestHTTPRunConnectorEscapesSlug: a slug with a path separator must not
// break the route — it travels percent-encoded.
func TestHTTPRunConnectorEscapesSlug(t *testing.T) {
	srv := newFakeEngine(t, 200, map[string]any{})
	c := newClient(srv)
	_, _ = c.RunConnector(context.Background(), "a/b")
	assert.Equal(t, "/connectors/a%2Fb/run", srv.lastEscaped,
		"the slug travels percent-encoded inside the path")
}

// TestHTTPRunConnectorErrors: the shared taxonomy applies — a 404 (the
// engine route not deployed yet) is an EngineError the worker retries,
// and the unconfigured binding refuses loudly with its marker set.
func TestHTTPRunConnectorErrors(t *testing.T) {
	srv := newFakeEngine(t, 404, map[string]any{"error": "unknown connector"})
	c := newClient(srv)
	_, err := c.RunConnector(context.Background(), "ghost")
	require.Error(t, err)
	var ee *aiengine.EngineError
	require.ErrorAs(t, err, &ee)
	assert.Equal(t, 404, ee.StatusCode)
	assert.False(t, aiengine.IsTransient(err), "4xx is not transient — the worker still retries it")

	_, err = aiengine.UnconfiguredClient{}.RunConnector(context.Background(), "x")
	require.Error(t, err)
	assert.True(t, aiengine.IsContractViolation(err),
		"the unconfigured binding fails loudly, never transient")
	assert.True(t, aiengine.IsUnconfigured(err),
		"the marker lets connector.run tell a deploy gap from drift")
}
