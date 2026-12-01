// Same rule main.tsx uses to start the MSW contract mock.
export const MOCK_ENABLED: boolean =
  import.meta.env.VITE_API_MOCK === 'true' ||
  (import.meta.env.DEV && import.meta.env.VITE_API_MOCK !== 'false')

// The deployed core-api request edge is real today, so the whole request edge
// leaves the mock on its own: the auth gateway, the ops reads, the workflow
// routes /v1/session, /v1/session/organization, /v1/me/preferences,
// /v1/inbox/quotes, /v1/quotes/{quoteId}, /v1/quotes/{quoteId}/pdf,
// /v1/rfqs/{rfqId}/attachments/{attachmentId}/content, /v1/rfqs/{id}/reprocess
// and the settings surfaces (rates, pricing rules, identity, connectors,
// repairs) all call the real API. VITE_CORE_API_MOCK=true opts the mocked
// workflow routes back into MSW for backend-less frontend work.
export const CORE_MOCK_ENABLED: boolean =
  MOCK_ENABLED && import.meta.env.VITE_CORE_API_MOCK === 'true'

// True only for the live-core hybrid: the global mock is active, but core-owned routes
// already bypass it. Private demo data still needs an explicit organization scope.
export const HYBRID_MOCK_ENABLED = MOCK_ENABLED && !CORE_MOCK_ENABLED
