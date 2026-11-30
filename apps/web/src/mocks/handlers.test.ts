import { createOpenApiHttp } from 'openapi-msw'
import type { paths } from '@quotepilot/contracts/web-api'
import { describe, expect, it } from 'vitest'

import { coreClient } from '@/api/client'

import { buildInboxQuotes, ORGANIZATIONS, sessionFixture } from './fixtures'

import { buildInboxQuotePage, loadSession, selectContractHandlers } from './handlers'
import { server } from './node'
import { buildQuoteDetail } from './quote-detail-fixtures'

const http = createOpenApiHttp<paths>({ baseUrl: 'http://localhost/api' })

function expectData<T>(result: { data?: T; error?: unknown }): T {
  expect(result.error).toBeUndefined()
  expect(result.data).toBeDefined()
  return result.data as T
}

describe('mock session persistence', () => {
  it('fills a session saved by an older mock with the fields it lacks', () => {
    localStorage.setItem(
      'quotepilot.mock.session',
      JSON.stringify({
        user: { id: sessionFixture.user.id, name: 'Marcelo C.', role: 'admin', language: 'en' },
        organization: { id: ORGANIZATIONS[1].id, name: 'Old name' },
      }),
    )

    const session = loadSession()

    expect(session.user).toMatchObject({ name: 'Marcelo C.', language: 'en' })
    expect(session.user.email).toBe(sessionFixture.user.email)
    expect(session.organization).toEqual(ORGANIZATIONS[1])
    expect(session.organizations).toEqual(ORGANIZATIONS)
  })

  it('falls back to the first organization when the saved one no longer exists', () => {
    localStorage.setItem(
      'quotepilot.mock.session',
      JSON.stringify({ organization: { id: 'missing' } }),
    )
    expect(loadSession().organization).toEqual(ORGANIZATIONS[0])
  })
})

describe('hybrid handler selection', () => {
  const sentinelQuote = {
    ...buildInboxQuotes(new Date('2026-01-01T12:00:00Z'))[0],
    id: 'aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa',
    customerName: 'Boundary Test Client',
  }
  const sentinelDetail = {
    ...buildQuoteDetail(sentinelQuote, sessionFixture.organization),
    quote: sentinelQuote,
  }
  const sentinelSession = {
    ...sessionFixture,
    user: { ...sessionFixture.user, name: 'Boundary Sentinel User' },
  }
  const credentials: string[] = []
  const observeCredentials = (request: Request) => {
    credentials.push(request.credentials)
  }

  const liveBoundaryHandlers = [
    http.get('/v1/session', ({ request, response }) => {
      observeCredentials(request)
      return response(200).json(sentinelSession)
    }),
    http.post('/v1/session/organization', ({ request, response }) => {
      observeCredentials(request)
      return response(200).json(sentinelSession)
    }),
    http.get('/v1/inbox/quotes', ({ request, response }) => {
      observeCredentials(request)
      return response(200).json(
        buildInboxQuotePage([], new Date('2026-01-01T12:00:00Z'), undefined, ''),
      )
    }),
    http.get('/v1/quotes/{quoteId}', ({ request, response }) => {
      observeCredentials(request)
      return response(200).json(sentinelDetail)
    }),
    http.patch('/v1/me/preferences', ({ request, response }) => {
      observeCredentials(request)
      return response(200).json(sentinelSession)
    }),
    http.post('/v1/rfqs/{id}/reprocess', ({ request, response }) => {
      observeCredentials(request)
      return response(202).json({ status: 'accepted', resumed_stage: 'rfq_price' })
    }),
  ]

  function installLiveBoundary() {
    credentials.length = 0
    server.resetHandlers(...selectContractHandlers(false), ...liveBoundaryHandlers)
  }

  it('passes core workflow routes to the named typed boundary handlers', async () => {
    installLiveBoundary()

    const [session, switched, inbox, detail, preferences, reprocess] = await Promise.all([
      coreClient.GET('/v1/session'),
      coreClient.POST('/v1/session/organization', {
        body: { organizationId: sessionFixture.organization.id },
      }),
      coreClient.GET('/v1/inbox/quotes'),
      coreClient.GET('/v1/quotes/{quoteId}', {
        params: { path: { quoteId: sentinelQuote.id } },
      }),
      coreClient.PATCH('/v1/me/preferences', { body: { name: 'Boundary Sentinel User' } }),
      coreClient.POST('/v1/rfqs/{id}/reprocess', {
        params: {
          header: { 'X-Organization-Id': sessionFixture.organization.id },
          path: { id: sentinelQuote.id },
        },
      }),
    ])

    expect(expectData(session).user.name).toBe('Boundary Sentinel User')
    expect(expectData(switched).user.name).toBe('Boundary Sentinel User')
    expect(expectData(inbox).items).toEqual([])
    expect(expectData(detail).quote.customerName).toBe('Boundary Test Client')
    expect(expectData(preferences).user.name).toBe('Boundary Sentinel User')
    expect(expectData(reprocess)).toEqual({ status: 'accepted', resumed_stage: 'rfq_price' })
    expect(credentials).toEqual(Array(6).fill('include'))
  })

  it('keeps unavailable routes mocked in live-hybrid mode', async () => {
    installLiveBoundary()

    const result = await coreClient.GET('/v1/rates/net-rate-tables')

    expect(expectData(result).items.length).toBeGreaterThan(0)
  })
})
