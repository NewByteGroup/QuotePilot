import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'

import { API_BASE_URL } from '@/api/client'

import { ORGANIZATIONS, sessionFixture } from './fixtures'
import { loadSession, selectContractHandlers } from './handlers'
import { server } from './node'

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
  function useLiveBoundary() {
    server.resetHandlers(
      ...selectContractHandlers(false),
      http.all('http://localhost/api/*', () => new HttpResponse(null, { status: 202 })),
    )
  }

  it('passes core workflow routes through to the API boundary', async () => {
    useLiveBoundary()
    const quoteId = sessionFixture.organization.id
    const json = { 'content-type': 'application/json' }
    const responses = await Promise.all([
      fetch(`${API_BASE_URL}/v1/session`),
      fetch(`${API_BASE_URL}/v1/session/organization`, {
        method: 'POST',
        headers: json,
        body: JSON.stringify({ organizationId: sessionFixture.organization.id }),
      }),
      fetch(`${API_BASE_URL}/v1/inbox/quotes`),
      fetch(`${API_BASE_URL}/v1/quotes/${quoteId}`),
      fetch(`${API_BASE_URL}/v1/me/preferences`, {
        method: 'PATCH',
        headers: json,
        body: JSON.stringify({ name: 'Marcelo Corner' }),
      }),
    ])

    expect(responses.map((response) => response.status)).toEqual([202, 202, 202, 202, 202])
  })

  it('keeps unavailable routes mocked in live-hybrid mode', async () => {
    useLiveBoundary()

    const response = await fetch(`${API_BASE_URL}/v1/rates/net-rate-tables`)

    expect(response.status).toBe(200)
    expect(await response.json()).toHaveProperty('items')
  })
})
