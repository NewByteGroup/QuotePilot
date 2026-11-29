// Same rule main.tsx uses to start the MSW contract mock.
export const MOCK_ENABLED: boolean =
  import.meta.env.VITE_API_MOCK === 'true' ||
  (import.meta.env.DEV && import.meta.env.VITE_API_MOCK !== 'false')

// The deployed core-api request edge is real today, so it can leave the mock on its
// own: VITE_CORE_API_MOCK=false bypasses the auth gateway, mocked ops reads and the
// exact workflow routes /v1/session, /v1/session/organization, /v1/inbox/quotes
// and /v1/quotes/{quoteId}. Rates, pricing, identity, connectors and repairs stay
// mocked; the settings mock is not mounted in live mode.
export const CORE_MOCK_ENABLED: boolean =
  MOCK_ENABLED && import.meta.env.VITE_CORE_API_MOCK !== 'false'
