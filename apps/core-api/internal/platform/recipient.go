package platform

import (
	"net/mail"
	"strings"
)

// SendRecipient is the single derivation of the customer address an
// outbound quote mail lands on: S5's claim phase refuses the send on
// ok=false, and GET /v1/quotes/{quoteId}'s expectedRecipient surfaces
// the same answer read-only (issue #120), so the field can never
// disagree with what the worker would use. mail.ParseAddress accepts
// display-name forms; only the bare addr-spec comes back.
//
//	to, ok := platform.SendRecipient(rfq.CustomerEmail)
func SendRecipient(email string) (string, bool) {
	addr, err := mail.ParseAddress(strings.TrimSpace(email))
	if err != nil {
		return "", false
	}
	return addr.Address, true
}
