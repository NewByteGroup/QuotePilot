package webapi

// GET /v1/quotes/{quoteId}/pdf and GET
// /v1/rfqs/{rfqId}/attachments/{attachmentId}/content — the web v1
// surface's two binary reads. Both stream object-storage bytes
// server-side (the web client never touches storage and no credential or
// signed URL crosses the wire); both scope their metadata read to one
// InTenantReadTx snapshot under RLS, close it, and only then touch the
// network — the quote_send worker's own rule that no database lock or
// pooled connection may span a storage call. Filenames and MIME types are
// attacker-controlled input off inbound mail, so Content-Disposition is
// RFC 6266/5987-encoded and the served Content-Type is validated before
// it reaches a header.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/auth/authapi"
	"github.com/NewByteGroup/QuotePilot/apps/core-api/internal/platform"
)

// GetQuotePdf implements the quote-PDF read. quoteId is the RFQ's id,
// exactly like the detail endpoint; the bytes are the latest version's
// pinned render. The refusal ladder mirrors the contract: no visible
// quote row is the uniform 404 (unknown, cross-tenant, pre-pricing and
// ignored RFQs indistinguishable), a visible row with an empty pin is the
// recoverable 409 quote_not_rendered.
func (e *Endpoints) GetQuotePdf(ctx context.Context, req authapi.GetQuotePdfRequestObject) (authapi.GetQuotePdfResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetQuotePdf401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var pin *pdfPin
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		p, found, err := loadQuotePdfPin(ctx, tx, uuid.UUID(req.QuoteID))
		if err != nil {
			return err
		}
		if found {
			pin = &p
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if pin == nil {
		return authapi.GetQuotePdf404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}, nil
	}
	if pin.key == "" {
		return authapi.GetQuotePdf409JSONResponse{
			ConflictJSONResponse: authapi.ConflictJSONResponse(authapi.NewError(authapi.ErrorCodeQuoteNotRendered)),
		}, nil
	}
	body, err := e.storage.Get(ctx, pin.key)
	if err != nil {
		return nil, fmt.Errorf("webapi: quote pdf: object %q: %w", pin.key, err)
	}
	disposition := contentDispositionInline(pin.quoteNumber + ".pdf")
	cacheControl, noSniff := binaryCacheControl, binaryNoSniff
	return authapi.GetQuotePdf200ApplicationPdfResponse{
		Body:          bytes.NewReader(body),
		ContentLength: int64(len(body)),
		Headers: authapi.GetQuotePdf200ResponseHeaders{
			ContentDisposition:  &disposition,
			CacheControl:        &cacheControl,
			XContentTypeOptions: &noSniff,
		},
	}, nil
}

// binaryCacheControl and binaryNoSniff are the hardening headers every
// binary 200 carries, declared in the contract for both routes: the bytes
// are cookie-authenticated tenant content, so a shared cache must never
// store them (a 200 is otherwise heuristically cacheable), and the
// declared or stored media type is authoritative — the browser must not
// sniff attacker-controlled bytes into something scriptable.
const (
	binaryCacheControl = "private, no-store"
	binaryNoSniff      = "nosniff"
)

// pdfPin is the latest version's render slice: the quote number the
// preview filename carries and the storage key the render pinned. key is
// the dereferenced column — "" for NULL or empty, one refusal branch.
type pdfPin struct {
	quoteNumber string
	key         string
}

// loadQuotePdfPin reads the newest version's pin under the detail's own
// visibility rule — an ignored or non-RFQ row is the same miss an unknown
// id is, so the audit page and its PDF can never disagree about existence.
func loadQuotePdfPin(ctx context.Context, tx pgx.Tx, rfqID uuid.UUID) (pdfPin, bool, error) {
	var p pdfPin
	var key *string
	err := tx.QueryRow(ctx, `
		SELECT q.quote_number, q.pdf_storage_key
		FROM app.quotes q
		JOIN app.rfq_requests r ON r.id = q.rfq_id
		WHERE q.rfq_id = $1 AND r.kind = 'RFQ' AND r.status <> 'IGNORED'
		ORDER BY q.version DESC LIMIT 1`, rfqID).
		Scan(&p.quoteNumber, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return pdfPin{}, false, nil
	}
	if err != nil {
		return pdfPin{}, false, fmt.Errorf("webapi: quote pdf: pin on %s: %w", rfqID, err)
	}
	if key != nil {
		p.key = *key
	}
	return p, true, nil
}

// GetRfqAttachmentContent implements the attachment read. The uniform 404
// covers every miss indistinguishably — unknown or cross-tenant ids in
// either half of the path and an attachment hung off a different RFQ —
// because RLS hides the cross-tenant rows and the rfq_id join condition
// hides the foreign-RFQ one.
func (e *Endpoints) GetRfqAttachmentContent(ctx context.Context, req authapi.GetRfqAttachmentContentRequestObject) (authapi.GetRfqAttachmentContentResponseObject, error) {
	orgID, ok := platform.OrgID(ctx)
	if !ok {
		return authapi.GetRfqAttachmentContent401JSONResponse{
			UnauthorizedJSONResponse: authapi.UnauthorizedJSONResponse(authapi.NewError(authapi.ErrorCodeUnauthenticated)),
		}, nil
	}
	var pin *attachmentPin
	err := e.runner.InTenantReadTx(ctx, orgID, func(ctx context.Context, tx pgx.Tx) error {
		p, found, err := loadAttachmentPin(ctx, tx, uuid.UUID(req.RfqID), uuid.UUID(req.AttachmentID))
		if err != nil {
			return err
		}
		if found {
			pin = &p
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if pin == nil {
		return authapi.GetRfqAttachmentContent404JSONResponse{
			NotFoundJSONResponse: authapi.NotFoundJSONResponse(authapi.NewError(authapi.ErrorCodeNotFound)),
		}, nil
	}
	body, err := e.storage.Get(ctx, pin.key)
	if err != nil {
		return nil, fmt.Errorf("webapi: attachment content: object %q: %w", pin.key, err)
	}
	return attachmentContentResponse{
		contentType: safeContentType(pin.mime),
		filename:    pin.filename,
		body:        body,
	}, nil
}

// attachmentPin is the row slice the stream needs: the storage key, the
// original filename the disposition carries and the declared MIME type.
type attachmentPin struct {
	key      string
	filename string
	mime     *string
}

// loadAttachmentPin reads the attachment under the detail's visibility
// rule for its RFQ. The double binding — id AND rfq_id — is what makes an
// attachment of a different same-tenant RFQ the same miss as an unknown
// id: the analyst who can see the RFQ never learns which of their org's
// other RFQs the attachment belongs to from this endpoint's behavior.
func loadAttachmentPin(ctx context.Context, tx pgx.Tx, rfqID, attachmentID uuid.UUID) (attachmentPin, bool, error) {
	var p attachmentPin
	err := tx.QueryRow(ctx, `
		SELECT a.storage_key, a.filename, a.mime_type
		FROM app.rfq_attachments a
		JOIN app.rfq_requests r ON r.id = a.rfq_id
		WHERE a.id = $1 AND a.rfq_id = $2 AND r.kind = 'RFQ' AND r.status <> 'IGNORED'`,
		attachmentID, rfqID).
		Scan(&p.key, &p.filename, &p.mime)
	if errors.Is(err, pgx.ErrNoRows) {
		return attachmentPin{}, false, nil
	}
	if err != nil {
		return attachmentPin{}, false, fmt.Errorf("webapi: attachment content: pin %s on %s: %w", attachmentID, rfqID, err)
	}
	return p, true, nil
}

// attachmentContentResponse is the hand-written response object for the
// attachment read: the generated
// GetRfqAttachmentContent200ApplicationOctetStreamResponse hard-sets the
// contract's fallback media type, but the wire type is the row's stored
// mime_type — dynamic per object — so the type implements the generated
// VisitGetRfqAttachmentContentResponse interface itself. The bytes ride
// whole in memory: ObjectStorage.Get returns a byte slice, so streaming
// chunk-by-chunk is not an option this interface offers — acceptable for
// email attachments, and the same shape the quote PDF takes.
type attachmentContentResponse struct {
	contentType string
	filename    string
	body        []byte
}

// VisitGetRfqAttachmentContentResponse writes the inline preview: the
// validated stored MIME type, the RFC 6266/5987 disposition and — only
// when the served type is a browser-active document — the sandboxed
// content policy. The bytes are attacker-controlled and inline markup
// would otherwise execute script in the core-api origin, where the
// session cookies are first-party; sandbox forces a unique origin with
// scripting off and default-src 'none' denies every subresource load.
// Passive types (PDFs, images, plain text, the octet-stream fallback)
// carry no CSP — they render no HTML document, and a blanket sandbox
// breaks inline PDF viewing in some browser PDF viewers.
func (r attachmentContentResponse) VisitGetRfqAttachmentContentResponse(w http.ResponseWriter) error {
	w.Header().Set("Content-Type", r.contentType)
	w.Header().Set("Content-Disposition", contentDispositionInline(r.filename))
	if activeDocumentContentType(r.contentType) {
		w.Header().Set("Content-Security-Policy", activeDocumentCSP)
	}
	w.Header().Set("Cache-Control", binaryCacheControl)
	w.Header().Set("X-Content-Type-Options", binaryNoSniff)
	if len(r.body) != 0 {
		w.Header().Set("Content-Length", fmt.Sprint(len(r.body)))
	}
	w.WriteHeader(http.StatusOK)
	_, err := io.Copy(w, bytes.NewReader(r.body))
	return err
}

// safeContentType validates the stored MIME type before it reaches a
// header: NULL, empty, unparseable or control-byte-bearing values all
// fall back to application/octet-stream — the column is attacker-controlled
// metadata the inbound mail declared, never verified against the bytes,
// and a CR/LF in it must never become header manipulation.
func safeContentType(mimeType *string) string {
	if mimeType == nil || *mimeType == "" {
		return "application/octet-stream"
	}
	v := *mimeType
	if !asciiOnly(v) {
		return "application/octet-stream"
	}
	if _, _, err := mime.ParseMediaType(v); err != nil {
		return "application/octet-stream"
	}
	return v
}

// asciiOnly reports whether every byte of s is printable ASCII (0x20-0x7E)
// — the header-safe range; DEL and control bytes fail.
func asciiOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7E {
			return false
		}
	}
	return true
}

// activeDocumentCSP is the content policy served on browser-active
// document types only: sandbox forces a unique origin with scripting
// off, default-src 'none' denies every subresource load the markup could
// request.
const activeDocumentCSP = "sandbox; default-src 'none'"

// activeDocumentContentType reports whether a validated served
// Content-Type is a browser-active document — one an inline preview can
// execute script from: HTML, XHTML and the whole XML family (text/xml,
// application/xml and every +xml suffix type, SVG included). The media
// type alone decides: parameters are ignored and the comparison is
// case-insensitive per RFC 2045. A value ParseMediaType cannot parse
// reads as passive — safeContentType already guarantees a parseable
// input, so this is belt-and-braces.
func activeDocumentContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	switch mediaType {
	case "text/html", "image/svg+xml", "application/xhtml+xml",
		"text/xml", "application/xml":
		return true
	}
	return strings.HasSuffix(mediaType, "+xml")
}

// contentDispositionInline builds the inline Content-Disposition for a
// user-controlled filename per RFC 6266: a quoted ASCII fallback — every
// byte outside printable ASCII, plus the quoted-string specials `"` and
// `\`, flattened to `_` — and, whenever the real name differs from that
// fallback, the RFC 5987 `filename*` carrying the UTF-8 original so a
// hostile or non-ASCII name reaches the browser intact but never breaks
// header quoting. An empty name degrades to a fixed placeholder rather
// than an empty quoted-string.
func contentDispositionInline(filename string) string {
	if filename == "" {
		return `inline; filename="file"`
	}
	fallback := asciiFilenameFallback(filename)
	if fallback == filename {
		return `inline; filename="` + filename + `"`
	}
	return `inline; filename="` + fallback + `"; filename*=UTF-8''` + rfc5987Encode(filename)
}

// asciiFilenameFallback flattens a filename to the quoted-string-safe
// ASCII shape: bytes outside 0x20-0x7E and the two specials become `_`.
func asciiFilenameFallback(filename string) string {
	var b strings.Builder
	b.Grow(len(filename))
	for i := 0; i < len(filename); i++ {
		c := filename[i]
		if c < 0x20 || c > 0x7E || c == '"' || c == '\\' {
			b.WriteByte('_')
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// rfc5987Encode percent-encodes s as an RFC 5987 ext-value: the attr-char
// set (ALPHA / DIGIT / the safe punctuation) passes verbatim, every other
// byte — space and the UTF-8 continuation bytes of non-ASCII names
// included — is percent-encoded uppercase.
func rfc5987Encode(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isAttrChar(c) {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// isAttrChar reports whether c belongs to the RFC 5987 attr-char set.
func isAttrChar(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '!', '#', '$', '&', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	}
	return false
}
