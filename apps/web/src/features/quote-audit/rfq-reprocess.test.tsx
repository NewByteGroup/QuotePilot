import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { mockProfile } from '@/mocks/auth-handlers'
import { buildInboxQuotes, sessionFixture } from '@/mocks/fixtures'
import { buildInboxQuotePage } from '@/mocks/handlers'
import { server } from '@/mocks/node'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'
import { renderApp } from '@/test/render'

const NOW = new Date('2026-01-01T12:00:00Z')
const RFQ_ID = '9f0e8d7c-6b5a-4c3d-8e2f-000000000002'
const VERSION_ID = '11111111-2222-4333-8444-000000002482'

function buildDetailFixture({
  quoteOverrides = {},
  approvalOverrides = {},
  nullPricing = false,
}: {
  quoteOverrides?: Partial<CoreSchemas['InboxQuote']>
  approvalOverrides?: Partial<CoreSchemas['QuoteApproval']>
  nullPricing?: boolean
} = {}): CoreSchemas['QuoteDetail'] {
  const baseQuote = buildInboxQuotes(NOW)[0]
  const quote: CoreSchemas['InboxQuote'] = {
    ...baseQuote,
    id: RFQ_ID,
    status: 'awaiting_review',
    quoteVersionId: nullPricing ? null : VERSION_ID,
    ...quoteOverrides,
  }
  const detail = buildQuoteDetail(quote, sessionFixture.organization)
  return {
    ...detail,
    pricing: nullPricing ? null : detail.pricing,
    approval: {
      ...detail.approval,
      quoteVersionId: nullPricing ? null : VERSION_ID,
      version: nullPricing ? null : 1,
      readiness: { ready: false, reason: nullPricing ? 'not_found' : 'superseded' },
      sendState: 'none',
      pdfReady: !nullPricing,
      ...approvalOverrides,
    },
  }
}

function installReprocessMocks({
  role = 'OWNER',
  detail = buildDetailFixture(),
}: {
  role?: CoreSchemas['MembershipRole'] | null
  detail?: CoreSchemas['QuoteDetail']
} = {}) {
  let detailCalls = 0

  server.use(
    http.get('*/me', () =>
      HttpResponse.json({
        ...mockProfile,
        memberships: role
          ? [
              {
                organization_id: sessionFixture.organization.id,
                name: sessionFixture.organization.name,
                slug: 'atlantico-cargo',
                role,
              },
            ]
          : [],
      }),
    ),
    http.get('*/v1/inbox/quotes', () =>
      HttpResponse.json(buildInboxQuotePage([detail.quote], NOW, undefined, '')),
    ),
    http.get(`*/v1/quotes/${detail.quote.id}`, () => {
      detailCalls += 1
      return HttpResponse.json(detail)
    }),
  )

  return {
    detail,
    getDetailCalls: () => detailCalls,
  }
}

describe('RFQ reprocess action (Reprocessar cotação)', () => {
  it.each<{
    label: string
    detail: CoreSchemas['QuoteDetail']
  }>([
    {
      label: 'awaiting_review with null pricing (parked before pricing)',
      detail: buildDetailFixture({ nullPricing: true }),
    },
    {
      label: 'awaiting_review with existing rejected quote version',
      detail: buildDetailFixture({ nullPricing: false }),
    },
  ])(
    'reprocesses an $label quote, sends X-Organization-Id, and refetches detail',
    async ({ detail }) => {
      const { getDetailCalls } = installReprocessMocks({ detail })
      const capturedHeaders: Array<string | null> = []

      server.use(
        http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, ({ request }) => {
          capturedHeaders.push(request.headers.get('X-Organization-Id'))
          return HttpResponse.json(
            { status: 'accepted', resumed_stage: 'rfq_price' },
            { status: 202 },
          )
        }),
      )

      renderApp(`/quotes/${detail.quote.id}`)
      const user = userEvent.setup()

      const button = await screen.findByRole('button', { name: 'Reprocessar cotação' })
      expect(button).toBeEnabled()
      await user.click(button)

      expect(await screen.findByRole('status')).toHaveTextContent(
        'Reprocessamento iniciado (etapa: precificação). Os dados serão atualizados em instantes.',
      )
      expect(capturedHeaders).toEqual([sessionFixture.organization.id])
      await waitFor(() => expect(getDetailCalls()).toBeGreaterThan(1))
    },
  )

  it('reprocesses ready_to_send when pdfReady is false and resumes rfq_render', async () => {
    const detail = buildDetailFixture({
      quoteOverrides: { status: 'ready_to_send' },
      approvalOverrides: {
        quoteVersionId: VERSION_ID,
        version: 1,
        readiness: { ready: false, reason: 'quote_not_rendered' },
        pdfReady: false,
      },
    })
    installReprocessMocks({ role: 'ADMIN', detail })

    server.use(
      http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, () =>
        HttpResponse.json({ status: 'accepted', resumed_stage: 'rfq_render' }, { status: 202 }),
      ),
    )

    renderApp(`/quotes/${detail.quote.id}`)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Reprocessar cotação' }))

    expect(await screen.findByRole('status')).toHaveTextContent('etapa: geração do PDF')
  })

  it.each<{
    label: string
    role?: CoreSchemas['MembershipRole'] | null
    detail: CoreSchemas['QuoteDetail']
  }>([
    {
      label: 'ready_to_send with pdfReady true',
      detail: buildDetailFixture({
        quoteOverrides: { status: 'ready_to_send' },
        approvalOverrides: { pdfReady: true, readiness: { ready: true, reason: 'ok' } },
      }),
    },
    {
      label: 'processing status',
      detail: buildDetailFixture({
        quoteOverrides: { status: 'processing' },
        nullPricing: true,
      }),
    },
    {
      label: 'sent status',
      detail: buildDetailFixture({
        quoteOverrides: { status: 'sent' },
        approvalOverrides: {
          sendState: 'sent',
          readiness: { ready: false, reason: 'already_approved' },
        },
      }),
    },
    {
      label: 'awaiting_review with non-none sendState',
      detail: buildDetailFixture({
        approvalOverrides: { sendState: 'queued' },
      }),
    },
    {
      label: 'missing active organization membership',
      role: null,
      detail: buildDetailFixture(),
    },
  ])('hides the reprocess button for $label', async ({ role = 'OWNER', detail }) => {
    installReprocessMocks({ role, detail })

    renderApp(`/quotes/${detail.quote.id}`)

    await screen.findByRole('heading', { name: /RFQ #/ })
    await waitFor(() =>
      expect(screen.queryByRole('button', { name: 'Reprocessar cotação' })).not.toBeInTheDocument(),
    )
  })

  it('shows retry alert on 409 rfq_busy without crashing', async () => {
    const { detail } = installReprocessMocks()

    server.use(
      http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, () =>
        HttpResponse.json(
          { error: 'rfq_busy', message: 'A worker holds the quote lock', status: 'NEEDS_REVIEW' },
          { status: 409 },
        ),
      ),
    )

    renderApp(`/quotes/${detail.quote.id}`)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Reprocessar cotação' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'A cotação já está em processamento. Aguarde alguns instantes e tente novamente.',
    )
  })

  it('shows updated-state alert and refetches detail on 409 rfq_not_parked', async () => {
    const { detail, getDetailCalls } = installReprocessMocks()

    server.use(
      http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, () =>
        HttpResponse.json(
          { error: 'rfq_not_parked', message: 'RFQ is not parked', status: 'PRICING' },
          { status: 409 },
        ),
      ),
    )

    renderApp(`/quotes/${detail.quote.id}`)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Reprocessar cotação' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Esta cotação não está mais aguardando revisão e não pode ser reprocessada agora. Os dados foram atualizados.',
    )
    await waitFor(() => expect(getDetailCalls()).toBeGreaterThan(1))
  })

  it('shows Retry-After wait message on 429 rate_limited', async () => {
    const { detail } = installReprocessMocks()

    server.use(
      http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, () =>
        HttpResponse.json(
          { error: 'rate_limited', message: 'Reprocess called too soon' },
          { status: 429, headers: { 'Retry-After': '42' } },
        ),
      ),
    )

    renderApp(`/quotes/${detail.quote.id}`)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Reprocessar cotação' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Reprocessamento recente em andamento. Aguarde 42s para tentar novamente.',
    )
  })

  it('shows permission alert on 403 forbidden', async () => {
    const { detail } = installReprocessMocks({ role: 'PRICING_ANALYST' })

    server.use(
      http.post(`*/v1/rfqs/${detail.quote.id}/reprocess`, () =>
        HttpResponse.json({ error: 'forbidden', message: 'Forbidden' }, { status: 403 }),
      ),
    )

    renderApp(`/quotes/${detail.quote.id}`)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Reprocessar cotação' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Você não tem permissão para reprocessar cotações nesta organização.',
    )
  })
})
