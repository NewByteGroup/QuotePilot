import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, waitFor } from '@testing-library/react'
import { http as mswHttp, HttpResponse } from 'msw'
import { createOpenApiHttp } from 'openapi-msw'
import type { paths } from '@quotepilot/contracts/web-api'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { buildInboxQuotes, ORGANIZATIONS, sessionFixture } from '@/mocks/fixtures'
import { buildInboxQuotePage } from '@/mocks/handlers'
import { server } from '@/mocks/node'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'

import { useInboxQuotes, usePdfDocument, useQuoteDetail } from './queries'

const http = createOpenApiHttp<paths>({ baseUrl: 'http://localhost/api' })

function emptyInboxPage(): CoreSchemas['InboxQuotePage'] {
  return buildInboxQuotePage([], new Date('2026-01-01T12:00:00Z'), undefined, '')
}

function wrapperWithSession(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>
  }
}

describe('organization-scoped quote queries', () => {
  it('uses the cached session organization instead of a drifted backend default', async () => {
    const displayedOrganization = ORGANIZATIONS[0]
    const backendDefaultOrganization = ORGANIZATIONS[1]
    let observedOrganization: string | null = null
    const driftedDefaultInboxHandler = http.get('/v1/inbox/quotes', ({ request, response }) => {
      observedOrganization = request.headers.get('X-Organization-Id')
      const backendOrganization = observedOrganization ?? backendDefaultOrganization.id
      const quotes =
        backendOrganization === displayedOrganization.id
          ? []
          : buildInboxQuotes(new Date('2026-01-01T12:00:00Z')).slice(0, 1)
      return response(200).json(
        buildInboxQuotePage(quotes, new Date('2026-01-01T12:00:00Z'), undefined, ''),
      )
    })
    server.use(driftedDefaultInboxHandler)

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['session'], {
      ...sessionFixture,
      organization: displayedOrganization,
    })
    const { result } = renderHook(() => useInboxQuotes(), {
      wrapper: wrapperWithSession(client),
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    expect(observedOrganization).toBe(displayedOrganization.id)
    expect(observedOrganization).not.toBe(backendDefaultOrganization.id)
    expect(result.current.data?.items).toEqual(emptyInboxPage().items)
  })

  it('uses the cached session organization on quote detail requests', async () => {
    const displayedOrganization = ORGANIZATIONS[0]
    const backendDefaultOrganization = ORGANIZATIONS[1]
    const quote = buildInboxQuotes(new Date('2026-01-01T12:00:00Z'))[0]
    const detail = buildQuoteDetail(quote, displayedOrganization)
    let observedOrganization: string | null = null
    const driftedDefaultDetailHandler = http.get(
      '/v1/quotes/{quoteId}',
      ({ request, response }) => {
        observedOrganization = request.headers.get('X-Organization-Id')
        const backendOrganization = observedOrganization ?? backendDefaultOrganization.id
        if (backendOrganization !== displayedOrganization.id) {
          return response(404).json({ error: 'not_found', message: 'Quote not found' })
        }
        return response(200).json(detail)
      },
    )
    server.use(driftedDefaultDetailHandler)

    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['session'], {
      ...sessionFixture,
      organization: displayedOrganization,
    })
    const { result } = renderHook(() => useQuoteDetail(quote.id), {
      wrapper: wrapperWithSession(client),
    })

    await waitFor(() => expect(result.current.isSuccess).toBe(true))

    expect(observedOrganization).toBe(displayedOrganization.id)
    expect(observedOrganization).not.toBe(backendDefaultOrganization.id)
    expect(result.current.data?.quote.id).toBe(quote.id)
  })
})

describe('usePdfDocument', () => {
  it('does not retry deterministic pdf document failures', async () => {
    const quote = buildInboxQuotes(new Date('2026-01-01T12:00:00Z'))[0]
    let requestCount = 0
    server.use(
      mswHttp.get(`*/v1/quotes/${quote.id}/pdf`, () => {
        requestCount += 1
        return HttpResponse.json(
          { error: 'quote_not_rendered', message: 'render missing' },
          { status: 409 },
        )
      }),
    )

    const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } })
    client.setQueryData(['session'], sessionFixture)
    const { result } = renderHook(() => usePdfDocument({ kind: 'quote', quoteId: quote.id }), {
      wrapper: wrapperWithSession(client),
    })

    await waitFor(() => expect(result.current.isError).toBe(true))

    expect(requestCount).toBe(1)
  })
})
