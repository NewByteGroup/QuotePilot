import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { mockMemberships, mockProfile } from '@/mocks/auth-handlers'
import { buildInboxQuotes, sessionFixture } from '@/mocks/fixtures'
import { buildInboxQuotePage } from '@/mocks/handlers'
import { server } from '@/mocks/node'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'
import { renderApp } from '@/test/render'

const NOW = new Date('2026-01-01T12:00:00Z')
const LINE_1_ID = '33333333-0001-4000-8000-000000000001'
const LINE_2_ID = '33333333-0001-4000-8000-000000000002'
const VERSION_1_ID = '44444444-0001-4000-8000-000000000001'
const VERSION_2_ID = '44444444-0002-4000-8000-000000000002'
const LINE_1_V2_ID = '55555555-0002-4000-8000-000000000001'

function editableQuoteFixture(overrides?: {
  status?: CoreSchemas['InboxQuoteStatus']
  approval?: Partial<CoreSchemas['QuoteApproval']>
  nullLineIds?: boolean
  withUsdDisplay?: boolean
}): {
  quote: CoreSchemas['InboxQuote']
  detail: CoreSchemas['QuoteDetail']
} {
  const baseQuote = buildInboxQuotes(NOW)[0]
  const quote: CoreSchemas['InboxQuote'] = {
    ...baseQuote,
    status: overrides?.status ?? 'ready_to_send',
    quoteVersionId: VERSION_1_ID,
    usdTotal: overrides?.withUsdDisplay ? { amount: '1600.00', currency: 'USD' } : null,
  }
  const detail: CoreSchemas['QuoteDetail'] = buildQuoteDetail(quote, sessionFixture.organization)
  if (!detail.pricing) throw new Error('Expected priced quote fixture')

  detail.approval = {
    ...detail.approval,
    quoteVersionId: VERSION_1_ID,
    version: 1,
    readiness: { ready: true, reason: 'ok' },
    sendState: 'none',
    ...overrides?.approval,
  }

  detail.pricing = {
    ...detail.pricing,
    sections: [
      {
        title: 'Taxas locais · Santos',
        source: null,
        note: null,
        items: [
          {
            label: 'THC destino (demo)',
            detail: null,
            inferred: false,
            lineItemId: overrides?.nullLineIds ? null : LINE_1_ID,
            amount: { amount: '1150.00', currency: 'BRL' },
            usdAmount: overrides?.withUsdDisplay
              ? { amount: '230.00', currency: 'USD' }
              : undefined,
          },
          {
            label: 'Frete marítimo',
            detail: 'vigência w44',
            inferred: false,
            lineItemId: overrides?.nullLineIds ? null : LINE_2_ID,
            amount: { amount: '2850.00', currency: 'EUR' },
            usdAmount: overrides?.withUsdDisplay
              ? { amount: '3100.00', currency: 'USD' }
              : undefined,
          },
        ],
      },
    ],
    usdDisplay: overrides?.withUsdDisplay
      ? {
          totalCost: { amount: '3000.00', currency: 'USD' },
          proposalTotal: { amount: '3330.00', currency: 'USD' },
          margin: { amount: '330.00', currency: 'USD' },
          rates: [{ source: 'PTAX', currency: 'USD', rateDate: '2026-03-13', rate: '5.00' }],
        }
      : null,
  }

  return { quote, detail }
}

function installRole(role: CoreSchemas['MembershipRole'] | null) {
  server.use(
    http.get('*/me', () =>
      HttpResponse.json({
        ...mockProfile,
        memberships:
          role === null ? [] : mockMemberships.map((m, idx) => (idx === 0 ? { ...m, role } : m)),
      }),
    ),
  )
}

function installQuoteHandlers(
  quote: CoreSchemas['InboxQuote'],
  detail: CoreSchemas['QuoteDetail'],
) {
  server.use(
    http.get('*/v1/inbox/quotes', () =>
      HttpResponse.json(buildInboxQuotePage([quote], NOW, undefined, '')),
    ),
    http.get(`*/v1/quotes/${quote.id}`, () => HttpResponse.json(detail)),
  )
}

describe('QuoteEditAction', () => {
  it.each(['OWNER', 'PRICING_ANALYST'] as const)(
    'enables Editar valores alongside Reprovar and Aprovar e enviar for %s on editable DRAFT',
    async (role) => {
      const { quote, detail } = editableQuoteFixture()
      installRole(role)
      installQuoteHandlers(quote, detail)

      renderApp(`/quotes/${quote.id}`)

      const editButton = await screen.findByRole('button', { name: 'Editar valores' })
      expect(editButton).toBeEnabled()
      expect(screen.getByRole('button', { name: 'Aprovar e enviar' })).toBeEnabled()
      expect(screen.getByRole('button', { name: 'Reprovar' })).toBeEnabled()
    },
  )

  it('disables Editar valores for ADMIN and when membership is missing', async () => {
    const { quote, detail } = editableQuoteFixture()
    installRole('ADMIN')
    installQuoteHandlers(quote, detail)

    const first = renderApp(`/quotes/${quote.id}`)
    expect(await screen.findByRole('button', { name: 'Editar valores' })).toBeDisabled()
    first.unmount()

    installRole(null)
    renderApp(`/quotes/${quote.id}`)
    expect(await screen.findByRole('button', { name: 'Editar valores' })).toBeDisabled()
  })

  it.each([
    ['already_approved', { readiness: { ready: false, reason: 'already_approved' as const } }],
    ['superseded', { readiness: { ready: false, reason: 'superseded' as const } }],
    ['not_found', { readiness: { ready: false, reason: 'not_found' as const } }],
    ['sent sendState', { sendState: 'sent' as const }],
    ['queued sendState', { sendState: 'queued' as const }],
    ['failed sendState', { sendState: 'failed' as const }],
    ['unknown sendState', { sendState: 'unknown' as const }],
    ['null quoteVersionId', { quoteVersionId: null }],
  ])('disables Editar valores when %s', async (_caseName, approvalPatch) => {
    const { quote, detail } = editableQuoteFixture({ approval: approvalPatch })
    installRole('OWNER')
    installQuoteHandlers(quote, detail)

    renderApp(`/quotes/${quote.id}`)
    expect(await screen.findByRole('button', { name: 'Editar valores' })).toBeDisabled()
  })

  it('disables Editar valores when all lineItemIds are null', async () => {
    const { quote, detail } = editableQuoteFixture({ nullLineIds: true })
    installRole('OWNER')
    installQuoteHandlers(quote, detail)

    renderApp(`/quotes/${quote.id}`)
    expect(await screen.findByRole('button', { name: 'Editar valores' })).toBeDisabled()
  })

  it('displays current version, cleaned labels, original currencies (even with USD display), internal note, and draft notice', async () => {
    const { quote, detail } = editableQuoteFixture({ withUsdDisplay: true })
    installRole('PRICING_ANALYST')
    installQuoteHandlers(quote, detail)

    const user = userEvent.setup()
    renderApp(`/quotes/${quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Editar valores' }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/v1/)).toBeInTheDocument()
    expect(within(dialog).getByText('THC destino')).toBeInTheDocument()
    expect(within(dialog).getByText('BRL')).toBeInTheDocument()
    expect(within(dialog).getByText('Frete marítimo')).toBeInTheDocument()
    expect(within(dialog).getByText('EUR')).toBeInTheDocument()

    const thcInput = within(dialog).getByLabelText(/THC destino/i)
    const freightInput = within(dialog).getByLabelText(/Frete marítimo/i)
    expect(thcInput).toHaveValue('1150.00')
    expect(freightInput).toHaveValue('2850.00')

    expect(within(dialog).getByLabelText(/nota interna/i)).toBeInTheDocument()
    expect(within(dialog).getByText(/não é enviada ao cliente/i)).toBeInTheDocument()
    expect(within(dialog).getByText(/nova versão DRAFT/i)).toBeInTheDocument()
  })

  it('validates unchanged and invalid inputs without sending POSTs and closes cleanly on Cancel', async () => {
    const { quote, detail } = editableQuoteFixture()
    let postCount = 0
    installRole('OWNER')
    installQuoteHandlers(quote, detail)
    server.use(
      http.post('*/quotes/:id/edit', () => {
        postCount += 1
        return HttpResponse.json(
          { id: VERSION_2_ID, quote_number: 'ATL-2026-0002', version: 2, status: 'DRAFT' },
          { status: 201 },
        )
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Editar valores' }))
    const dialog = await screen.findByRole('dialog')

    // Unchanged submit blocked
    await user.click(within(dialog).getByRole('button', { name: /salvar/i }))
    expect(within(dialog).getByText(/altere ao menos um valor/i)).toBeInTheDocument()
    expect(postCount).toBe(0)

    // Equivalent representation ("1150,00" == "1150.00") is still unchanged
    const thcInput = within(dialog).getByLabelText(/THC destino/i)
    await user.clear(thcInput)
    await user.type(thcInput, '1150,00')
    await user.click(within(dialog).getByRole('button', { name: /salvar/i }))
    expect(within(dialog).getByText(/altere ao menos um valor/i)).toBeInTheDocument()
    expect(postCount).toBe(0)

    // Negative / non-numeric / >2 decimals blocked
    for (const invalidValue of ['-10', 'abc', '10.123']) {
      await user.clear(thcInput)
      await user.type(thcInput, invalidValue)
      await user.click(within(dialog).getByRole('button', { name: /salvar/i }))
      expect(thcInput).toHaveAttribute('aria-invalid', 'true')
      expect(postCount).toBe(0)
    }

    // Cancel sends nothing and closes dialog
    await user.click(within(dialog).getByRole('button', { name: /cancelar/i }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(postCount).toBe(0)
  })

  it('submits only changed lines with comma normalized to dot, prevents double-click, refetches, and shows DRAFT banner', async () => {
    const { quote, detail } = editableQuoteFixture()
    const capturedRequests: Array<{
      pathId: string
      orgId: string | null
      body: CoreSchemas['EditQuoteRequest']
    }> = []
    let detailFetchCount = 0
    let inboxFetchCount = 0

    let resolveEdit!: () => void
    const editGate = new Promise<void>((resolve) => {
      resolveEdit = resolve
    })

    const updatedDetail: CoreSchemas['QuoteDetail'] = {
      ...detail,
      approval: {
        ...detail.approval,
        quoteVersionId: VERSION_2_ID,
        version: 2,
      },
      pricing: {
        ...detail.pricing!,
        sections: [
          {
            ...detail.pricing!.sections[0],
            items: [
              {
                ...detail.pricing!.sections[0].items[0],
                lineItemId: LINE_1_V2_ID,
                amount: { amount: '1250.50', currency: 'BRL' },
              },
              detail.pricing!.sections[0].items[1],
            ],
          },
        ],
      },
    }

    installRole('OWNER')
    server.use(
      http.get('*/v1/inbox/quotes', () => {
        inboxFetchCount += 1
        return HttpResponse.json(buildInboxQuotePage([quote], NOW, undefined, ''))
      }),
      http.get(`*/v1/quotes/${quote.id}`, () => {
        detailFetchCount += 1
        return HttpResponse.json(detailFetchCount >= 2 ? updatedDetail : detail)
      }),
      http.post('*/quotes/:id/edit', async ({ params, request }) => {
        const body = (await request.json()) as CoreSchemas['EditQuoteRequest']
        capturedRequests.push({
          pathId: String(params.id),
          orgId: request.headers.get('X-Organization-Id'),
          body,
        })
        await editGate
        return HttpResponse.json(
          {
            id: VERSION_2_ID,
            quote_number: 'ATL-2026-0002',
            version: 2,
            status: 'DRAFT',
          } satisfies CoreSchemas['EditQuoteResponse'],
          { status: 201 },
        )
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Editar valores' }))
    const dialog = await screen.findByRole('dialog')

    const thcInput = within(dialog).getByLabelText(/THC destino/i)
    await user.clear(thcInput)
    await user.type(thcInput, '1250,5')

    const noteInput = within(dialog).getByLabelText(/nota interna/i)
    await user.type(noteInput, 'Ajuste comercial acordado')

    const submitButton = within(dialog).getByRole('button', { name: /salvar/i })
    await user.dblClick(submitButton)

    expect(capturedRequests).toHaveLength(1)
    expect(capturedRequests[0].pathId).toBe(VERSION_1_ID)
    expect(capturedRequests[0].pathId).not.toBe(quote.id)
    expect(capturedRequests[0].orgId).toBe(sessionFixture.organization.id)
    expect(capturedRequests[0].body).toEqual({
      edits: [{ line_item_id: LINE_1_ID, amount: '1250.50' }],
      note: 'Ajuste comercial acordado',
    })

    const inboxBeforeResolve = inboxFetchCount
    resolveEdit()

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    await waitFor(() => expect(detailFetchCount).toBeGreaterThanOrEqual(2))
    await waitFor(() => expect(inboxFetchCount).toBeGreaterThan(inboxBeforeResolve))

    const banner = await screen.findByRole('status')
    expect(banner).toHaveTextContent('ATL-2026-0002')
    expect(banner).toHaveTextContent('v2')
    expect(banner).toHaveTextContent(/DRAFT|rascunho/i)
    expect(banner).not.toHaveTextContent(/aprovada e enviada/i)
  })

  it('handles 409 quote_superseded by refetching, disabling submit when superseded, and not auto-resubmitting', async () => {
    const { quote, detail } = editableQuoteFixture()
    const supersededDetail: CoreSchemas['QuoteDetail'] = {
      ...detail,
      approval: {
        ...detail.approval,
        readiness: { ready: false, reason: 'superseded' },
      },
    }
    let detailFetchCount = 0
    let editPostCount = 0

    installRole('OWNER')
    server.use(
      http.get('*/v1/inbox/quotes', () =>
        HttpResponse.json(buildInboxQuotePage([quote], NOW, undefined, '')),
      ),
      http.get(`*/v1/quotes/${quote.id}`, () => {
        detailFetchCount += 1
        return HttpResponse.json(detailFetchCount >= 2 ? supersededDetail : detail)
      }),
      http.post('*/quotes/:id/edit', () => {
        editPostCount += 1
        return HttpResponse.json(
          { error: 'quote_superseded', message: 'Quote version superseded' },
          { status: 409 },
        )
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Editar valores' }))
    const dialog = await screen.findByRole('dialog')
    const thcInput = within(dialog).getByLabelText(/THC destino/i)
    await user.clear(thcInput)
    await user.type(thcInput, '1300.00')
    await user.click(within(dialog).getByRole('button', { name: /salvar/i }))

    const alert = await within(dialog).findByRole('alert')
    expect(alert).toHaveTextContent(/substituída|desatualizada/i)
    expect(editPostCount).toBe(1)
    await waitFor(() => expect(detailFetchCount).toBeGreaterThanOrEqual(2))
    await waitFor(() =>
      expect(within(dialog).getByRole('button', { name: /salvar/i })).toBeDisabled(),
    )
  })

  it.each([
    [409, 'quote_not_draft', /rascunho|DRAFT/i],
    [422, 'validation_failed', /validação/i],
    [403, 'forbidden', /permissão/i],
    [404, 'not_found', /não encontrada/i],
  ] as const)(
    'shows actionable Portuguese error on HTTP %i (%s)',
    async (status, code, pattern) => {
      const { quote, detail } = editableQuoteFixture()
      installRole('OWNER')
      installQuoteHandlers(quote, detail)
      server.use(
        http.post('*/quotes/:id/edit', () =>
          HttpResponse.json({ error: code, message: 'Server error detail' }, { status }),
        ),
      )

      const user = userEvent.setup()
      renderApp(`/quotes/${quote.id}`)

      await user.click(await screen.findByRole('button', { name: 'Editar valores' }))
      const dialog = await screen.findByRole('dialog')
      const thcInput = within(dialog).getByLabelText(/THC destino/i)
      await user.clear(thcInput)
      await user.type(thcInput, '1300.00')
      await user.click(within(dialog).getByRole('button', { name: /salvar/i }))

      const alert = await within(dialog).findByRole('alert')
      expect(alert).toHaveTextContent(pattern)
    },
  )

  it('shows actionable Portuguese error on network failure', async () => {
    const { quote, detail } = editableQuoteFixture()
    installRole('OWNER')
    installQuoteHandlers(quote, detail)
    server.use(http.post('*/quotes/:id/edit', () => HttpResponse.error()))

    const user = userEvent.setup()
    renderApp(`/quotes/${quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Editar valores' }))
    const dialog = await screen.findByRole('dialog')
    const thcInput = within(dialog).getByLabelText(/THC destino/i)
    await user.clear(thcInput)
    await user.type(thcInput, '1300.00')
    await user.click(within(dialog).getByRole('button', { name: /salvar/i }))

    const alert = await within(dialog).findByRole('alert')
    expect(alert).toHaveTextContent(/comunicação|servidor/i)
  })
})
