package webapi

// Pure-unit proofs of the header-encoding helpers the binary reads rely
// on: filenames and MIME types are attacker-controlled input off inbound
// mail, so the exact byte shapes these functions emit are the security
// boundary — no database needed.

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestContentDispositionInline(t *testing.T) {
	for _, tc := range []struct {
		name     string
		filename string
		want     string
	}{
		{
			name:     "clean ascii rides the plain quoted form",
			filename: "spec.pdf",
			want:     `inline; filename="spec.pdf"`,
		},
		{
			name:     "spaces survive inside the quoted-string",
			filename: "packing list.pdf",
			want:     `inline; filename="packing list.pdf"`,
		},
		{
			name:     "empty degrades to the placeholder",
			filename: "",
			want:     `inline; filename="file"`,
		},
		{
			name:     "quote flattens in the fallback and percent-encodes in the ext form",
			filename: `we"ird.pdf`,
			want:     `inline; filename="we_ird.pdf"; filename*=UTF-8''we%22ird.pdf`,
		},
		{
			name:     "backslash flattens in the fallback and percent-encodes in the ext form",
			filename: `a\b.pdf`,
			want:     `inline; filename="a_b.pdf"; filename*=UTF-8''a%5Cb.pdf`,
		},
		{
			name:     "CR LF never survive either form raw",
			filename: "evil\r\nx.pdf",
			want:     `inline; filename="evil__x.pdf"; filename*=UTF-8''evil%0D%0Ax.pdf`,
		},
		{
			name:     "utf-8 percent-encodes byte-wise in the ext form",
			filename: "cotação.pdf",
			// ç and ã are two UTF-8 bytes each — the byte-wise fallback
			// flattens every one of them, the ext form keeps them exact.
			want: `inline; filename="cota____o.pdf"; filename*=UTF-8''cota%C3%A7%C3%A3o.pdf`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, contentDispositionInline(tc.filename))
		})
	}
}

func TestSafeContentType(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, tc := range []struct {
		name string
		mime *string
		want string
	}{
		{"nil falls back", nil, "application/octet-stream"},
		{"empty falls back", str(""), "application/octet-stream"},
		{"plain type passes verbatim", str("application/pdf"), "application/pdf"},
		{"image type passes verbatim", str("image/png"), "image/png"},
		{"parameters pass verbatim", str("text/plain; charset=utf-8"), "text/plain; charset=utf-8"},
		{"CR injection falls back", str("text/html\r\nX-Evil: 1"), "application/octet-stream"},
		{"LF injection falls back", str("text/html\nX-Evil: 1"), "application/octet-stream"},
		{"non-ascii falls back", str("application/pdfé"), "application/octet-stream"},
		{"control byte falls back", str("text/html\x00"), "application/octet-stream"},
		{"unparseable garbage falls back", str("not a mime type at all ;;"), "application/octet-stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, safeContentType(tc.mime))
		})
	}
}

func TestActiveDocumentContentType(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		want        bool
	}{
		{"html is active", "text/html", true},
		{"html is case-insensitive", "Text/HTML", true},
		{"html with parameters is active", "text/html; charset=utf-8", true},
		{"svg is active", "image/svg+xml", true},
		{"xhtml is active", "application/xhtml+xml", true},
		{"text xml is active", "text/xml", true},
		{"application xml is active", "application/xml", true},
		{"any +xml suffix is active", "application/atom+xml", true},
		{"+xml suffix is case-insensitive", "Application/Atom+XML", true},
		{"+xml suffix ignores parameters", "application/rss+xml; charset=utf-8", true},
		{"pdf is passive", "application/pdf", false},
		{"png is passive", "image/png", false},
		{"plain text is passive", "text/plain", false},
		{"plain text with parameters is passive", "text/plain; charset=utf-8", false},
		{"octet-stream fallback is passive", "application/octet-stream", false},
		{"unparseable reads passive", "not a mime type at all ;;", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, activeDocumentContentType(tc.contentType))
		})
	}
}
