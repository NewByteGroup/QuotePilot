package webapi_test

// Real-Postgres proofs of the two binary-content reads of the web v1
// surface: GET /v1/quotes/{quoteId}/pdf streams the current version's
// pinned render and GET /v1/rfqs/{rfqId}/attachments/{attachmentId}/content
// streams one email attachment — both off object storage server-side,
// both behind the same Authenticate+ResolveTenant chain the audit detail
// mounts, both uniform-404 across the tenant boundary (RLS is the proof,
// not a WHERE clause the test trusts).

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/testenv"
)

// pdfFixture is the byte slice the fake storage serves; the tests assert
// byte-exact streaming, so the content must be distinguishable from any
// other fixture.
var pdfFixture = []byte("%PDF-1.7 fake render bytes\n")

// seedRfqForContent is the minimal READY RFQ the binary reads hang off.
func seedRfqForContent(t *testing.T, r *rig, org uuid.UUID, number int) uuid.UUID {
	t.Helper()
	return seedRfq(t, r.db, org, rfqSeed{
		number: number, customerEmail: "content@cust.dev", subject: "Content freight",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
}

// attachmentKey is the storage-key shape rfq_ingest writes (spec RFC-002
// stage 1): tenants/{org}/rfqs/{rfq}/{id}-{filename}.
func attachmentKey(org, rfq, id uuid.UUID, filename string) string {
	return "tenants/" + org.String() + "/rfqs/" + rfq.String() + "/" + id.String() + "-" + filename
}

// TestQuotePdfStreamsPinnedRender: the 200 streams the pinned object's
// exact bytes with the pdf media type and the quote-number filename.
func TestQuotePdfStreamsPinnedRender(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "pdf-a")
	uid, _ := seedWebUser(t, "pdf", "PDF User")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 51)

	key := "tenants/" + org.String() + "/quotes/" + uuid.NewString() + "_v1.pdf"
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0042", version: 1, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &key,
	})
	require.NoError(t, r.storage.Put(context.Background(), key, pdfFixture))

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String()+"/pdf", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body, err := io.ReadAll(rec.Result().Body)
	require.NoError(t, err)
	assert.Equal(t, pdfFixture, body, "the response must be the stored bytes verbatim")
	assert.Equal(t, "application/pdf", rec.Header().Get("Content-Type"))
	assert.Equal(t, `inline; filename="ACME-2026-0042.pdf"`, rec.Header().Get("Content-Disposition"))
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"),
		"cookie-authenticated bytes must never sit in a shared cache")
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"),
		"the declared pdf media type is authoritative")
}

// TestQuotePdfServesLatestVersion: several versions exist — the bytes are
// the NEWEST version's pinned render, never a superseded predecessor's.
func TestQuotePdfServesLatestVersion(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "pdfv-a")
	uid, _ := seedWebUser(t, "pdfv", "PDF Version")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 52)

	oldKey := "tenants/" + org.String() + "/quotes/" + uuid.NewString() + "_v1.pdf"
	newKey := "tenants/" + org.String() + "/quotes/" + uuid.NewString() + "_v2.pdf"
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0043", version: 1, status: "SUPERSEDED",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &oldKey,
	})
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0044", version: 2, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &newKey,
	})
	require.NoError(t, r.storage.Put(context.Background(), oldKey, []byte("%PDF-1.7 OLD\n")))
	newBytes := []byte("%PDF-1.7 NEW\n")
	require.NoError(t, r.storage.Put(context.Background(), newKey, newBytes))

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String()+"/pdf", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body, err := io.ReadAll(rec.Result().Body)
	require.NoError(t, err)
	assert.Equal(t, newBytes, body, "the current version's render, not the superseded one")
	assert.Equal(t, `inline; filename="ACME-2026-0044.pdf"`, rec.Header().Get("Content-Disposition"))
}

// TestQuotePdfLatestUnrendered409: a new version retires the rendered one
// without inheriting the key (issue #122's edit never copies it) — the
// current version having no pin is the recoverable 409 even though a
// superseded version still carries one.
func TestQuotePdfLatestUnrendered409(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "pdfu-a")
	uid, _ := seedWebUser(t, "pdfu", "PDF Unrendered")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 53)

	oldKey := "tenants/" + org.String() + "/quotes/" + uuid.NewString() + "_v1.pdf"
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0045", version: 1, status: "SUPERSEDED",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &oldKey,
	})
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0046", version: 2, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
	})

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String()+"/pdf", org.String())

	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t,
		`{"error":"quote_not_rendered","message":"the quote PDF is still rendering — retry once it is ready"}`,
		rec.Body.String())
}

// TestQuotePdf409NotRendered: the only version pins no key — the render
// has not landed, the recoverable conflict.
func TestQuotePdf409NotRendered(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "pdfn-a")
	uid, _ := seedWebUser(t, "pdfn", "PDF Null")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 54)
	seedQuoteRow(t, r.db, org, rfq, quoteSeed{
		quoteNumber: "ACME-2026-0047", version: 1, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
	})

	rec := r.get(t, uid, "/v1/quotes/"+rfq.String()+"/pdf", org.String())

	assert.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
	assert.JSONEq(t,
		`{"error":"quote_not_rendered","message":"the quote PDF is still rendering — retry once it is ready"}`,
		rec.Body.String())
}

// TestQuotePdf404s: unknown, cross-tenant, pre-pricing and ignored ids
// are the same uniform 404 — nothing reveals which case it was.
func TestQuotePdf404s(t *testing.T) {
	r := newRig(t, now)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "pdf404-a")
	testenv.SeedOrganization(t, orgB, "pdf404-b")
	uid, _ := seedWebUser(t, "pdf404", "PDF 404")
	seedWebMembership(t, orgA, uid, platform.RoleAdmin, now.Add(-24*time.Hour))

	// Org B owns a fully rendered quote — invisible from org A.
	otherRfq := seedRfq(t, r.db, orgB, rfqSeed{
		number: 1, customerEmail: "b@cust.dev", subject: "B freight",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	key := "tenants/" + orgB.String() + "/quotes/" + uuid.NewString() + "_v1.pdf"
	seedQuoteRow(t, r.db, orgB, otherRfq, quoteSeed{
		version: 1, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &key,
	})
	// Org A's own pre-pricing RFQ — no quote row at all.
	prePricing := seedRfq(t, r.db, orgA, rfqSeed{
		number: 2, customerEmail: "a@cust.dev", subject: "Early RFQ",
		status: "PARSING", receivedAt: now.Add(-time.Hour),
	})
	// Org A's ignored RFQ with a quote row — invisible like the detail.
	ignored := seedRfq(t, r.db, orgA, rfqSeed{
		number: 3, customerEmail: "ig@cust.dev", subject: "Ignored RFQ",
		status: "IGNORED", receivedAt: now.Add(-time.Hour),
	})
	seedQuoteRow(t, r.db, orgA, ignored, quoteSeed{
		version: 1, status: "DRAFT",
		margin: "0.15", cost: "9800.00", price: "11270.00", conf: "0.91",
		pdfKey: &key,
	})

	for _, tc := range []struct {
		name string
		id   string
	}{
		{"unknown id", uuid.NewString()},
		{"cross-tenant id", otherRfq.String()},
		{"pre-pricing rfq, no quote row", prePricing.String()},
		{"ignored rfq", ignored.String()},
	} {
		rec := r.get(t, uid, "/v1/quotes/"+tc.id+"/pdf", orgA.String())
		assert.Equal(t, http.StatusNotFound, rec.Code, tc.name)
		assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`, rec.Body.String(), tc.name)
	}
}

// TestAttachmentContentStreams: the 200 streams the exact bytes under the
// stored mime type with the original filename inline.
func TestAttachmentContentStreams(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "att-a")
	uid, _ := seedWebUser(t, "att", "Attachment User")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 61)

	mime := "image/png"
	attID := uuid.New()
	key := attachmentKey(org, rfq, attID, "chart.png")
	seeded := seedAttachmentWithID(t, r, org, rfq, attID, "chart.png", key, &mime, 4096)
	pngBytes := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 1, 2, 3}
	require.NoError(t, r.storage.Put(context.Background(), key, pngBytes))

	rec := r.get(t, uid, "/v1/rfqs/"+rfq.String()+"/attachments/"+seeded.String()+"/content", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body, err := io.ReadAll(rec.Result().Body)
	require.NoError(t, err)
	assert.Equal(t, pngBytes, body, "the response must be the stored bytes verbatim")
	assert.Equal(t, "image/png", rec.Header().Get("Content-Type"), "the stored mime type leads")
	assert.Equal(t, `inline; filename="chart.png"`, rec.Header().Get("Content-Disposition"))
	assert.Empty(t, rec.Header().Get("Content-Security-Policy"),
		"a PNG is a passive type — the sandbox rides only on browser-active documents")
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"),
		"cookie-authenticated bytes must never sit in a shared cache")
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"),
		"the stored mime type is authoritative — no sniffing it into something scriptable")
}

// TestAttachmentContentNullMime: a NULL mime_type falls back to
// application/octet-stream — the contract's documented default.
func TestAttachmentContentNullMime(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "attn-a")
	uid, _ := seedWebUser(t, "attn", "Attachment Null")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 62)

	attID := uuid.New()
	key := attachmentKey(org, rfq, attID, "data.bin")
	seeded := seedAttachmentWithID(t, r, org, rfq, attID, "data.bin", key, nil, 128)
	require.NoError(t, r.storage.Put(context.Background(), key, []byte("binary-ish")))

	rec := r.get(t, uid, "/v1/rfqs/"+rfq.String()+"/attachments/"+seeded.String()+"/content", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "application/octet-stream", rec.Header().Get("Content-Type"))
	assert.Equal(t, `inline; filename="data.bin"`, rec.Header().Get("Content-Disposition"))
	assert.Empty(t, rec.Header().Get("Content-Security-Policy"),
		"the octet-stream fallback is a passive type — no CSP")
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
}

// TestAttachmentContentActiveDocumentSandboxed: a text/html attachment is
// a browser-active document — the exact `sandbox; default-src 'none'`
// policy rides on the types an inline preview can execute script from,
// and on them only.
func TestAttachmentContentActiveDocumentSandboxed(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "atth-a")
	uid, _ := seedWebUser(t, "atth", "Attachment HTML")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 65)

	mime := "text/html"
	attID := uuid.New()
	key := attachmentKey(org, rfq, attID, "page.html")
	seeded := seedAttachmentWithID(t, r, org, rfq, attID, "page.html", key, &mime, 512)
	require.NoError(t, r.storage.Put(context.Background(), key, []byte("<html><body>hi</body></html>")))

	rec := r.get(t, uid, "/v1/rfqs/"+rfq.String()+"/attachments/"+seeded.String()+"/content", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "text/html", rec.Header().Get("Content-Type"))
	assert.Equal(t, "sandbox; default-src 'none'", rec.Header().Get("Content-Security-Policy"),
		"inline markup must never execute script in the core-api origin")
	assert.Equal(t, "private, no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
}

// TestAttachmentContent404s: every miss shape is the same uniform 404 —
// unknown ids, a cross-tenant RFQ, a cross-tenant attachment, and the
// same-org attachment hung off a DIFFERENT RFQ (the rfq_id join condition,
// not RLS, hides that one).
func TestAttachmentContent404s(t *testing.T) {
	r := newRig(t, now)
	orgA, orgB := uuid.New(), uuid.New()
	testenv.SeedOrganization(t, orgA, "a404-a")
	testenv.SeedOrganization(t, orgB, "a404-b")
	uid, _ := seedWebUser(t, "a404", "Attachment 404")
	seedWebMembership(t, orgA, uid, platform.RoleAdmin, now.Add(-24*time.Hour))

	rfqA := seedRfqForContent(t, r, orgA, 71)
	otherRfqA := seedRfqForContent(t, r, orgA, 72)
	rfqB := seedRfq(t, r.db, orgB, rfqSeed{
		number: 1, customerEmail: "b@cust.dev", subject: "B freight",
		status: "READY", receivedAt: now.Add(-time.Hour),
	})
	mime := "application/pdf"
	// Org A's own attachment on rfqA — the valid baseline.
	attA := seedAttachment(t, r.db, orgA, rfqA, "a.pdf", attachmentKey(orgA, rfqA, uuid.New(), "a.pdf"), &mime, 10)
	// Org A's attachment on the OTHER rfq — the foreign-RFQ miss.
	attOtherRfq := seedAttachment(t, r.db, orgA, otherRfqA, "other.pdf", attachmentKey(orgA, otherRfqA, uuid.New(), "other.pdf"), &mime, 10)
	// Org B's attachment — cross-tenant.
	attB := seedAttachment(t, r.db, orgB, rfqB, "b.pdf", attachmentKey(orgB, rfqB, uuid.New(), "b.pdf"), &mime, 10)

	for _, tc := range []struct {
		name         string
		rfq          string
		attachmentID string
	}{
		{"unknown rfq", uuid.NewString(), attA.String()},
		{"unknown attachment", rfqA.String(), uuid.NewString()},
		{"cross-tenant rfq with own attachment", rfqB.String(), attA.String()},
		{"cross-tenant attachment", rfqA.String(), attB.String()},
		{"cross-tenant pair", rfqB.String(), attB.String()},
		{"attachment of a different same-org rfq", rfqA.String(), attOtherRfq.String()},
	} {
		rec := r.get(t, uid, "/v1/rfqs/"+tc.rfq+"/attachments/"+tc.attachmentID+"/content", orgA.String())
		assert.Equal(t, http.StatusNotFound, rec.Code, tc.name)
		assert.JSONEq(t, `{"error":"not_found","message":"the requested resource does not exist"}`, rec.Body.String(), tc.name)
	}
}

// TestAttachmentContentSanitizesDisposition: the filename is
// attacker-controlled input off the inbound mail — CR/LF, quotes and
// backslashes must never reach the header verbatim; the RFC 5987 form
// carries the real name.
func TestAttachmentContentSanitizesDisposition(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "atts-a")
	uid, _ := seedWebUser(t, "atts", "Attachment Hostile")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 63)

	hostile := "evil\"\r\nX-Injected: 1\\name.pdf"
	attID := uuid.New()
	key := attachmentKey(org, rfq, attID, "safe-key.pdf")
	mime := "application/pdf"
	seeded := seedAttachmentWithID(t, r, org, rfq, attID, hostile, key, &mime, 10)
	require.NoError(t, r.storage.Put(context.Background(), key, []byte("x")))

	rec := r.get(t, uid, "/v1/rfqs/"+rfq.String()+"/attachments/"+seeded.String()+"/content", org.String())

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	disposition := rec.Header().Get("Content-Disposition")
	assert.NotContains(t, disposition, "\r", "no raw CR may reach the header")
	assert.NotContains(t, disposition, "\n", "no raw LF may reach the header")
	assert.NotContains(t, disposition, "X-Injected: 1\\", "the backslash form must not survive")
	assert.Contains(t, disposition, "inline;")
	assert.Contains(t, disposition, "filename*=UTF-8''", "the RFC 5987 form carries the real name")
}

// TestAttachmentContentMissingObject500: the row pins a key whose object
// is gone — metadata/content drift is a server fault, never a 404 that
// would tell the analyst the attachment does not exist.
func TestAttachmentContentMissingObject500(t *testing.T) {
	r := newRig(t, now)
	org := uuid.New()
	testenv.SeedOrganization(t, org, "attm-a")
	uid, _ := seedWebUser(t, "attm", "Attachment Missing")
	seedWebMembership(t, org, uid, platform.RoleAdmin, now.Add(-24*time.Hour))
	rfq := seedRfqForContent(t, r, org, 64)

	mime := "application/pdf"
	attID := uuid.New()
	key := attachmentKey(org, rfq, attID, "gone.pdf")
	seeded := seedAttachmentWithID(t, r, org, rfq, attID, "gone.pdf", key, &mime, 10)
	// No Put — the object is absent.

	rec := r.get(t, uid, "/v1/rfqs/"+rfq.String()+"/attachments/"+seeded.String()+"/content", org.String())

	assert.Equal(t, http.StatusInternalServerError, rec.Code, rec.Body.String())
}

// seedAttachmentWithID seeds one attachment row with a caller-pinned id —
// the storage key derives from it, so the content tests need the id
// before the row exists.
func seedAttachmentWithID(t *testing.T, r *rig, org, rfq, id uuid.UUID, filename, storageKey string, mime *string, size int64) uuid.UUID {
	t.Helper()
	require.NoError(t, r.db.InTenantTx(context.Background(), org, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO app.rfq_attachments
				(id, organization_id, rfq_id, filename, storage_key, mime_type, size_bytes)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, org, rfq, filename, storageKey, mime, size)
		return err
	}))
	return id
}
