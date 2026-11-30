// Package quotes holds the tenant-facing quote operations of the staged
// pipeline — POST /quotes/{id}/approve, the analyst's central act (spec
// 2026-11-11-staged-quote-pipeline section 4 "Approval"), POST
// /quotes/{id}/reject, the terminal refusal (issue #123), and POST
// /quotes/{id}/edit, the manual sell correction that versions like a
// recalculation (issue #122). The endpoints plug into the auth strict
// surface as its Quotes delegate: oapi-codegen emits one
// StrictServerInterface for the whole contract, so the methods are
// generated in authapi while the handlers live here with their
// tenant-transaction dependencies.
package quotes
