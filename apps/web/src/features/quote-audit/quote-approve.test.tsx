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

const NOW = new Date('2026-11-30T12:00:00Z')
const RFQ_ID = '11111111-1111-4111-8111-111111111111'
const VERSION_1_ID = '22222222-2222-4222-8222-222222222222'
const VERSION_2_ID = '33333333-3333-4333-8333-333333333333'
const SYNTHETIC_RECIPIENT = 'buyer@synthetic.test'

function buildReadyDetail(overrides?: {
  approval?: Partial<CoreSchemas['QuoteApproval']>
  quote?: Partial<CoreSchemas['InboxQuote']>
}): CoreSchemas['QuoteDetail'] {
  const baseQuote: CoreSchemas['InboxQuote'] = {
    ...buildInboxQuotes(NOW)[0],
    id: RFQ_ID,
    quoteVersionId: VERSION_1_ID,
    status: 'ready_to_send',
    ...overrides?.quote,
  }
  const detail = buildQuoteDetail(baseQuote, sessionFixture.organization)
  return {
    ...detail,
    approval: {
      quoteVersionId: VERSION_1_ID,
      version: 3,
      readiness: { ready: true, reason: 'ok' },
      sendState: 'none',
      pdfReady: true,
      expectedRecipient: SYNTHETIC_RECIPIENT,
      ...overrides?.approval,
    },
  }
}

function installDetail(detail: CoreSchemas['QuoteDetail']) {
  server.use(
    http.get(`*/v1/quotes/${detail.quote.id}`, () => HttpResponse.json(detail)),
    http.get('*/v1/inbox/quotes', () =>
      HttpResponse.json(buildInboxQuotePage([detail.quote], NOW, undefined, '')),
    ),
  )
}

function installMeRole(role: CoreSchemas['MembershipRole'] | null) {
  const memberships: CoreSchemas['Membership'][] =
    role === null
      ? []
      : [
          {
            ...mockMemberships[0],
            organization_id: sessionFixture.organization.id,
            role,
          },
        ]
  server.use(http.get('*/me', () => HttpResponse.json({ ...mockProfile, memberships })))
}

describe('Quote approval and send (#115)', () => {
  it.each<{
    label: string
    approval: Partial<CoreSchemas['QuoteApproval']>
    explanation: RegExp
  }>([
    {
      label: 'quote_not_rendered',
      approval: { readiness: { ready: false, reason: 'quote_not_rendered' }, pdfReady: false },
      explanation: /PDF.*não.*gerado|aguarde/i,
    },
    {
      label: 'negative_margin',
      approval: { readiness: { ready: false, reason: 'negative_margin' } },
      explanation: /margem negativa/i,
    },
    {
      label: 'superseded',
      approval: { readiness: { ready: false, reason: 'superseded' } },
      explanation: /substituída|desatualizada/i,
    },
    {
      label: 'not_found',
      approval: {
        quoteVersionId: null,
        version: null,
        readiness: { ready: false, reason: 'not_found' },
        pdfReady: false,
      },
      explanation: /nenhuma versão/i,
    },
    {
      label: 'missing expectedRecipient',
      approval: { expectedRecipient: null },
      explanation: /destinatário/i,
    },
  ])('disables approve and explains $label', async ({ approval, explanation }) => {
    installDetail(buildReadyDetail({ approval }))
    renderApp(`/quotes/${RFQ_ID}`)

    const approveButton = await screen.findByRole('button', { name: 'Aprovar e enviar' })
    expect(approveButton).toBeDisabled()
    expect(screen.getByText(explanation)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reprovar' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Editar valores' })).toBeDisabled()
  })

  it('fails closed when user has no membership or an unauthorized role', async () => {
    installMeRole(null)
    installDetail(buildReadyDetail())
    renderApp(`/quotes/${RFQ_ID}`)

    const approveButton = await screen.findByRole('button', { name: 'Aprovar e enviar' })
    expect(approveButton).toBeDisabled()
    expect(screen.getByText(/sem permissão|não tem permissão/i)).toBeInTheDocument()
  })

  it('fails closed for an unrecognized role', async () => {
    installMeRole('VIEWER' as unknown as CoreSchemas['MembershipRole'])
    installDetail(buildReadyDetail())
    renderApp(`/quotes/${RFQ_ID}`)

    const approveButton = await screen.findByRole('button', { name: 'Aprovar e enviar' })
    expect(approveButton).toBeDisabled()
    expect(screen.getByText(/sem permissão|não tem permissão/i)).toBeInTheDocument()
  })

  it.each(['OWNER', 'ADMIN', 'PRICING_ANALYST'] as const)(
    'enables approve for %s on both audit and approval email pages',
    async (role) => {
      installMeRole(role)
      installDetail(buildReadyDetail())

      const auditView = renderApp(`/quotes/${RFQ_ID}`)
      expect(await screen.findByRole('button', { name: 'Aprovar e enviar' })).toBeEnabled()
      auditView.unmount()

      renderApp(`/quotes/${RFQ_ID}/aprovacao`)
      expect(
        await screen.findByRole('button', { name: 'Aprovar e enviar ao cliente' }),
      ).toBeEnabled()
    },
  )

  it('shows exact version, recipient, and real-email warning in confirmation dialog; cancel sends 0 POSTs', async () => {
    let postCount = 0
    installDetail(buildReadyDetail())
    server.use(
      http.post('*/quotes/:id/approve', () => {
        postCount += 1
        return HttpResponse.json({
          id: VERSION_1_ID,
          status: 'APPROVED_SENT',
          approved_at: '2026-11-30T12:05:00Z',
          approved_by_user_id: mockProfile.id,
        })
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('v3')).toBeInTheDocument()
    expect(within(dialog).getByText(SYNTHETIC_RECIPIENT)).toBeInTheDocument()
    expect(within(dialog).getAllByText(/e-mail real/i).length).toBeGreaterThan(0)
    expect(within(dialog).getAllByText(/PDF/i).length).toBeGreaterThan(0)
    expect(within(dialog).getAllByText(/thread original/i).length).toBeGreaterThan(0)

    await user.click(within(dialog).getByRole('button', { name: 'Cancelar' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(postCount).toBe(0)
  })

  it('posts to quoteVersionId (not rfqId) with X-Organization-Id and prevents duplicate POST on double-click', async () => {
    const calls: { id: string; orgId: string | null }[] = []
    let resolveApprove!: () => void
    const approvePending = new Promise<void>((resolve) => {
      resolveApprove = resolve
    })

    let currentDetail = buildReadyDetail()
    server.use(
      http.get(`*/v1/quotes/${RFQ_ID}`, () => HttpResponse.json(currentDetail)),
      http.get('*/v1/inbox/quotes', () =>
        HttpResponse.json(buildInboxQuotePage([currentDetail.quote], NOW, undefined, '')),
      ),
      http.post('*/quotes/:id/approve', async ({ params, request }) => {
        calls.push({
          id: String(params.id),
          orgId: request.headers.get('X-Organization-Id'),
        })
        await approvePending
        currentDetail = buildReadyDetail({
          approval: {
            readiness: { ready: false, reason: 'already_approved' },
            sendState: 'queued',
          },
        })
        return HttpResponse.json({
          id: VERSION_1_ID,
          status: 'DRAFT',
          approved_at: '2026-11-30T12:05:00Z',
          approved_by_user_id: mockProfile.id,
        })
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))
    const dialog = await screen.findByRole('dialog')
    const confirmBtn = within(dialog).getByRole('button', { name: /Confirmar/i })

    await user.dblClick(confirmBtn)

    await waitFor(() => expect(calls).toHaveLength(1))
    expect(calls[0].id).toBe(VERSION_1_ID)
    expect(calls[0].id).not.toBe(RFQ_ID)
    expect(calls[0].orgId).toBe(sessionFixture.organization.id)

    resolveApprove()

    expect(await screen.findByText(/Aprovada · envio na fila/i)).toBeInTheDocument()
    expect(screen.queryByText(/Enviado/i)).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Aprovar e enviar' })).toBeDisabled()
  })

  it('works from ApprovalEmailPage and displays queued without claiming Enviado before refetch settles', async () => {
    let detailCalls = 0
    const initialDetail = buildReadyDetail()
    server.use(
      http.get(`*/v1/quotes/${RFQ_ID}`, () => {
        detailCalls += 1
        return HttpResponse.json(initialDetail)
      }),
      http.get('*/v1/inbox/quotes', () =>
        HttpResponse.json(buildInboxQuotePage([initialDetail.quote], NOW, undefined, '')),
      ),
      http.post('*/quotes/:id/approve', ({ params }) => {
        expect(params.id).toBe(VERSION_1_ID)
        expect(params.id).not.toBe(RFQ_ID)
        return HttpResponse.json({
          id: VERSION_1_ID,
          status: 'DRAFT',
          approved_at: '2026-11-30T12:05:00Z',
          approved_by_user_id: mockProfile.id,
        })
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}/aprovacao`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar ao cliente' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: /Confirmar/i }))

    expect(await screen.findByText(/Aprovada · envio na fila/i)).toBeInTheDocument()
    expect(screen.queryByText(/Enviado ao cliente/i)).not.toBeInTheDocument()
    expect(detailCalls).toBeGreaterThanOrEqual(2)
  })

  it.each<{
    sendState: CoreSchemas['QuoteSendState']
    expectedText: RegExp
    forbidSent?: boolean
  }>([
    { sendState: 'queued', expectedText: /Aprovada · envio na fila/i, forbidSent: true },
    { sendState: 'sent', expectedText: /Enviado ao cliente/i },
    { sendState: 'failed', expectedText: /envio do e-mail falhou/i, forbidSent: true },
    { sendState: 'unknown', expectedText: /status de envio não confirmado/i, forbidSent: true },
  ])(
    'renders authoritative sendState=$sendState',
    async ({ sendState, expectedText, forbidSent }) => {
      installDetail(
        buildReadyDetail({
          approval: {
            readiness: { ready: false, reason: 'already_approved' },
            sendState,
          },
          quote: { status: sendState === 'sent' ? 'sent' : 'ready_to_send' },
        }),
      )

      renderApp(`/quotes/${RFQ_ID}`)

      expect(await screen.findByText(expectedText)).toBeInTheDocument()
      if (forbidSent) {
        expect(screen.queryByText(/Enviado ao cliente/i)).not.toBeInTheDocument()
        expect(screen.queryByRole('button', { name: 'Enviado' })).not.toBeInTheDocument()
      }
    },
  )

  it.each<{
    name: string
    status: number
    code: CoreSchemas['ErrorCode']
    expectedAlert: RegExp
  }>([
    {
      name: '409 quote_not_rendered',
      status: 409,
      code: 'quote_not_rendered',
      expectedAlert: /PDF ainda não está pronto/i,
    },
    {
      name: '409 negative_margin',
      status: 409,
      code: 'negative_margin',
      expectedAlert: /Margem negativa/i,
    },
    {
      name: '403 forbidden',
      status: 403,
      code: 'forbidden',
      expectedAlert: /Sem permissão para aprovar/i,
    },
    {
      name: '404 not_found',
      status: 404,
      code: 'not_found',
      expectedAlert: /não encontrada|tente novamente/i,
    },
  ])('displays actionable error for $name', async ({ status, code, expectedAlert }) => {
    installDetail(buildReadyDetail())
    server.use(
      http.post('*/quotes/:id/approve', () =>
        HttpResponse.json({ error: code, message: 'Server error detail' }, { status }),
      ),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: /Confirmar/i }))

    expect(await screen.findByRole('alert')).toHaveTextContent(expectedAlert)
  })

  it('handles 409 quote_superseded by refetching the current version without auto-approving it', async () => {
    const approvedIds: string[] = []
    let detailFetchCount = 0
    server.use(
      http.get(`*/v1/quotes/${RFQ_ID}`, () => {
        detailFetchCount += 1
        if (detailFetchCount === 1) {
          return HttpResponse.json(buildReadyDetail())
        }
        return HttpResponse.json(
          buildReadyDetail({
            quote: { quoteVersionId: VERSION_2_ID },
            approval: {
              quoteVersionId: VERSION_2_ID,
              version: 4,
              readiness: { ready: true, reason: 'ok' },
              sendState: 'none',
            },
          }),
        )
      }),
      http.get('*/v1/inbox/quotes', () =>
        HttpResponse.json(buildInboxQuotePage([buildReadyDetail().quote], NOW, undefined, '')),
      ),
      http.post('*/quotes/:id/approve', ({ params }) => {
        approvedIds.push(String(params.id))
        return HttpResponse.json(
          { error: 'quote_superseded', message: 'Quote version superseded' },
          { status: 409 },
        )
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: /Confirmar/i }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/Versão desatualizada/i)
    await waitFor(() => expect(detailFetchCount).toBeGreaterThanOrEqual(2))
    expect(approvedIds).toEqual([VERSION_1_ID])

    // Confirming again now targets the reloaded v4 (VERSION_2_ID), only after explicit user action
    await user.click(screen.getByRole('button', { name: 'Aprovar e enviar' }))
    const nextDialog = await screen.findByRole('dialog')
    expect(within(nextDialog).getByText('v4')).toBeInTheDocument()
  })

  it('handles 409 quote_not_draft by refetching and showing actionable error', async () => {
    let detailFetchCount = 0
    server.use(
      http.get(`*/v1/quotes/${RFQ_ID}`, () => {
        detailFetchCount += 1
        return HttpResponse.json(
          detailFetchCount === 1
            ? buildReadyDetail()
            : buildReadyDetail({
                approval: {
                  readiness: { ready: false, reason: 'already_approved' },
                  sendState: 'queued',
                },
              }),
        )
      }),
      http.get('*/v1/inbox/quotes', () =>
        HttpResponse.json(buildInboxQuotePage([buildReadyDetail().quote], NOW, undefined, '')),
      ),
      http.post('*/quotes/:id/approve', () =>
        HttpResponse.json(
          { error: 'quote_not_draft', message: 'Quote is not draft' },
          { status: 409 },
        ),
      ),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: /Confirmar/i }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/não pode mais ser aprovada/i)
    await waitFor(() => expect(detailFetchCount).toBeGreaterThanOrEqual(2))
  })

  it('displays actionable error on network failure', async () => {
    installDetail(buildReadyDetail())
    server.use(http.post('*/quotes/:id/approve', () => HttpResponse.error()))

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Aprovar e enviar' }))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByRole('button', { name: /Confirmar/i }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      /Não foi possível aprovar.*tente novamente/i,
    )
  })
})
