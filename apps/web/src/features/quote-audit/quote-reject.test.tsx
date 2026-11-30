import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderHook, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import type { ReactNode } from 'react'
import { describe, expect, it } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { useActiveOrgRole } from '@/api/quote-reject'
import { buildInboxQuotes, ORGANIZATIONS, sessionFixture } from '@/mocks/fixtures'
import { mockProfile } from '@/mocks/auth-handlers'
import { buildInboxQuotePage } from '@/mocks/handlers'
import { server } from '@/mocks/node'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'
import { renderApp } from '@/test/render'

const NOW = new Date('2026-01-01T12:00:00Z')
const RFQ_ID = '9f0e8d7c-6b5a-4c3d-8e2f-000000000001'
const VERSION_1_ID = '11111111-2222-4333-8444-000000002481'
const VERSION_2_ID = '11111111-2222-4333-8444-000000002482'

function buildDetailFixture(
  overrides: Partial<CoreSchemas['QuoteApproval']> = {},
  quoteOverrides: Partial<CoreSchemas['InboxQuote']> = {},
): CoreSchemas['QuoteDetail'] {
  const baseQuote = buildInboxQuotes(NOW)[0]
  const quote: CoreSchemas['InboxQuote'] = {
    ...baseQuote,
    id: RFQ_ID,
    quoteVersionId: VERSION_1_ID,
    ...quoteOverrides,
  }
  const detail = buildQuoteDetail(quote, sessionFixture.organization)
  return {
    ...detail,
    approval: {
      ...detail.approval,
      quoteVersionId: VERSION_1_ID,
      version: 1,
      readiness: { ready: true, reason: 'ok' },
      sendState: 'none',
      ...overrides,
    },
  }
}

function installAuditMocks({
  role = 'OWNER',
  detail = buildDetailFixture(),
}: {
  role?: CoreSchemas['MembershipRole'] | null
  detail?: CoreSchemas['QuoteDetail']
} = {}) {
  let detailCalls = 0
  let inboxCalls = 0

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
    http.get('*/v1/inbox/quotes', () => {
      inboxCalls += 1
      return HttpResponse.json(buildInboxQuotePage([detail.quote], NOW, undefined, ''))
    }),
    http.get(`*/v1/quotes/${detail.quote.id}`, () => {
      detailCalls += 1
      return HttpResponse.json(detail)
    }),
  )

  return {
    detail,
    getDetailCalls: () => detailCalls,
    getInboxCalls: () => inboxCalls,
  }
}

describe('useActiveOrgRole', () => {
  it('returns null while me is loading or when no membership matches active organization', () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    client.setQueryData(['session'], sessionFixture)
    const wrapper = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    )

    const loadingResult = renderHook(() => useActiveOrgRole(), { wrapper })
    expect(loadingResult.result.current).toBeNull()

    client.setQueryData(['me'], {
      ...mockProfile,
      memberships: [
        {
          organization_id: ORGANIZATIONS[1].id,
          name: ORGANIZATIONS[1].name,
          slug: 'pacifico-log',
          role: 'OWNER',
        },
      ],
    })

    const mismatchResult = renderHook(() => useActiveOrgRole(), { wrapper })
    expect(mismatchResult.result.current).toBeNull()
  })
})

describe('Audited quote rejection (Reprovar)', () => {
  it.each<{
    role: CoreSchemas['MembershipRole']
    reason: CoreSchemas['ApprovalReadinessReason']
  }>([
    { role: 'OWNER', reason: 'ok' },
    { role: 'PRICING_ANALYST', reason: 'ok' },
    { role: 'OWNER', reason: 'quote_not_rendered' },
    { role: 'PRICING_ANALYST', reason: 'negative_margin' },
  ])(
    'enables Reprovar for $role on unapproved DRAFT ($reason) and keeps Editar disabled',
    async ({ role, reason }) => {
      const { detail } = installAuditMocks({
        role,
        detail: buildDetailFixture({ readiness: { ready: reason === 'ok', reason } }),
      })

      renderApp(`/quotes/${detail.quote.id}`)

      const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
      await waitFor(() => expect(rejectButton).toBeEnabled())
      const approveButton = screen.getByRole('button', { name: 'Aprovar e enviar' })
      if (reason === 'ok') {
        expect(approveButton).toBeEnabled()
      } else {
        expect(approveButton).toBeDisabled()
      }
      expect(screen.getByRole('button', { name: 'Editar valores' })).toBeDisabled()
    },
  )

  it.each<{
    label: string
    role: CoreSchemas['MembershipRole'] | null
    approval: Partial<CoreSchemas['QuoteApproval']>
  }>([
    { label: 'ADMIN role', role: 'ADMIN', approval: {} },
    { label: 'missing membership', role: null, approval: {} },
    {
      label: 'already_approved',
      role: 'OWNER',
      approval: { readiness: { ready: false, reason: 'already_approved' } },
    },
    {
      label: 'superseded',
      role: 'OWNER',
      approval: { readiness: { ready: false, reason: 'superseded' } },
    },
    {
      label: 'missing version',
      role: 'OWNER',
      approval: {
        quoteVersionId: null,
        version: null,
        readiness: { ready: false, reason: 'not_found' },
      },
    },
    {
      label: 'sent state',
      role: 'OWNER',
      approval: { sendState: 'sent' },
    },
    {
      label: 'queued send state',
      role: 'PRICING_ANALYST',
      approval: { sendState: 'queued' },
    },
    {
      label: 'failed send state',
      role: 'OWNER',
      approval: { sendState: 'failed' },
    },
    {
      label: 'unknown send state',
      role: 'PRICING_ANALYST',
      approval: { sendState: 'unknown' },
    },
  ])('disables Reprovar when ineligible ($label)', async ({ role, approval }) => {
    const { detail } = installAuditMocks({
      role,
      detail: buildDetailFixture(approval),
    })

    renderApp(`/quotes/${detail.quote.id}`)

    const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
    expect(rejectButton).toBeDisabled()
  })

  it('validates required reason (empty and whitespace-only) and closes cleanly on Cancel', async () => {
    const { detail } = installAuditMocks({
      role: 'PRICING_ANALYST',
      detail: buildDetailFixture({ version: 3 }),
    })
    let postCount = 0
    server.use(
      http.post('*/quotes/:id/reject', () => {
        postCount += 1
        return HttpResponse.json({})
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${detail.quote.id}`)

    const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
    await waitFor(() => expect(rejectButton).toBeEnabled())
    await user.click(rejectButton)

    const dialog = await screen.findByRole('dialog')
    expect(dialog).toHaveTextContent('v3')
    expect(dialog).toHaveTextContent(/decisão auditada/i)
    expect(dialog).toHaveTextContent(/não exclui/i)
    expect(dialog).toHaveTextContent(/não envia/i)

    const textarea = screen.getByLabelText(/motivo da reprovação/i)
    expect(textarea).toBeRequired()

    await user.click(screen.getByRole('button', { name: 'Confirmar reprovação' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/motivo/i)
    expect(textarea).toHaveAttribute('aria-invalid', 'true')
    expect(postCount).toBe(0)

    await user.type(textarea, '   \n\t  ')
    await user.click(screen.getByRole('button', { name: 'Confirmar reprovação' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(/motivo/i)
    expect(postCount).toBe(0)

    await user.click(screen.getByRole('button', { name: 'Cancelar' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(postCount).toBe(0)
  })

  it('sends POST /quotes/{quoteVersionId}/reject with X-Organization-Id and trimmed reason, guards double-click, and prevents repeat reject', async () => {
    const mocks = installAuditMocks({
      role: 'OWNER',
      detail: buildDetailFixture({ version: 2 }),
    })
    let observedPathId: string | undefined
    let observedOrgHeader: string | null = null
    let observedBody: CoreSchemas['RejectQuoteRequest'] | null = null
    let postCount = 0
    let resolvePost!: () => void
    const postDeferred = new Promise<void>((resolve) => {
      resolvePost = resolve
    })

    server.use(
      http.post('*/quotes/:id/reject', async ({ params, request }) => {
        postCount += 1
        observedPathId = String(params.id)
        observedOrgHeader = request.headers.get('X-Organization-Id')
        observedBody = (await request.json()) as CoreSchemas['RejectQuoteRequest']
        await postDeferred
        return HttpResponse.json({
          id: VERSION_1_ID,
          status: 'REJECTED',
          rejected_at: '2026-11-30T18:00:00Z',
          rejected_by_user_id: mockProfile.id,
        } satisfies CoreSchemas['RejectQuoteResponse'])
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${mocks.detail.quote.id}`)

    const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
    await waitFor(() => expect(rejectButton).toBeEnabled())
    await user.click(rejectButton)

    const textarea = await screen.findByLabelText(/motivo da reprovação/i)
    await user.type(textarea, '  Tarifa fora da tabela vigente  ')

    const confirmButton = screen.getByRole('button', { name: 'Confirmar reprovação' })
    const cancelButton = screen.getByRole('button', { name: 'Cancelar' })
    await user.dblClick(confirmButton)

    expect(postCount).toBe(1)
    expect(confirmButton).toBeDisabled()
    expect(cancelButton).toBeDisabled()
    await user.keyboard('{Escape}')
    expect(screen.getByRole('dialog')).toBeInTheDocument()

    resolvePost()

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())

    expect(observedPathId).toBe(VERSION_1_ID)
    expect(observedPathId).not.toBe(RFQ_ID)
    expect(observedOrgHeader).toBe(sessionFixture.organization.id)
    expect(observedBody).toEqual({ reason: 'Tarifa fora da tabela vigente' })

    const banner = await screen.findByRole('status')
    expect(banner).toHaveTextContent(/v2/)
    expect(banner).toHaveTextContent(/REJECTED/)

    await waitFor(() => expect(mocks.getDetailCalls()).toBeGreaterThanOrEqual(2))
    expect(rejectButton).toBeDisabled()
  })

  it('handles 409 quote_superseded by refetching without auto-rejecting the newer version', async () => {
    let version = 1
    let currentVersionId = VERSION_1_ID
    const postCalls: string[] = []
    let detailFetches = 0

    server.use(
      http.get('*/me', () =>
        HttpResponse.json({
          ...mockProfile,
          memberships: [
            {
              organization_id: sessionFixture.organization.id,
              name: sessionFixture.organization.name,
              slug: 'atlantico-cargo',
              role: 'OWNER',
            },
          ],
        }),
      ),
      http.get(`*/v1/quotes/${RFQ_ID}`, () => {
        detailFetches += 1
        return HttpResponse.json(
          buildDetailFixture(
            { quoteVersionId: currentVersionId, version },
            { quoteVersionId: currentVersionId },
          ),
        )
      }),
      http.post('*/quotes/:id/reject', ({ params }) => {
        postCalls.push(String(params.id))
        version = 2
        currentVersionId = VERSION_2_ID
        return HttpResponse.json(
          { error: 'quote_superseded', message: 'Quote version superseded' },
          { status: 409 },
        )
      }),
    )

    const user = userEvent.setup()
    renderApp(`/quotes/${RFQ_ID}`)

    const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
    await waitFor(() => expect(rejectButton).toBeEnabled())
    await user.click(rejectButton)
    await user.type(await screen.findByLabelText(/motivo da reprovação/i), 'Margem incorreta')
    await user.click(screen.getByRole('button', { name: 'Confirmar reprovação' }))

    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent(/substituída/i)
    expect(screen.getByRole('button', { name: 'Confirmar reprovação' })).toBeDisabled()
    await waitFor(() => expect(detailFetches).toBeGreaterThanOrEqual(2))
    expect(postCalls).toEqual([VERSION_1_ID])
  })

  it.each<{
    name: string
    status: number
    code: CoreSchemas['ErrorCode']
    expectedText: RegExp
    expectRefetch?: boolean
  }>([
    {
      name: '409 quote_not_draft',
      status: 409,
      code: 'quote_not_draft',
      expectedText: /rascunho ativo/i,
      expectRefetch: true,
    },
    {
      name: '403 forbidden',
      status: 403,
      code: 'forbidden',
      expectedText: /permissão/i,
    },
    {
      name: '422 validation_failed',
      status: 422,
      code: 'validation_failed',
      expectedText: /motivo inválido/i,
    },
    {
      name: '404 not_found',
      status: 404,
      code: 'not_found',
      expectedText: /não encontrada/i,
    },
  ])(
    'shows actionable PT-BR alert on $name',
    async ({ status, code, expectedText, expectRefetch }) => {
      const mocks = installAuditMocks({ role: 'OWNER' })
      server.use(
        http.post('*/quotes/:id/reject', () =>
          HttpResponse.json({ error: code, message: 'Server error detail' }, { status }),
        ),
      )

      const user = userEvent.setup()
      renderApp(`/quotes/${mocks.detail.quote.id}`)

      const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
      await waitFor(() => expect(rejectButton).toBeEnabled())
      await user.click(rejectButton)
      await user.type(await screen.findByLabelText(/motivo da reprovação/i), 'Motivo de teste')
      await user.click(screen.getByRole('button', { name: 'Confirmar reprovação' }))

      expect(await screen.findByRole('alert')).toHaveTextContent(expectedText)
      if (expectRefetch) {
        await waitFor(() => expect(mocks.getDetailCalls()).toBeGreaterThanOrEqual(2))
      }
    },
  )

  it('shows actionable PT-BR alert on network error', async () => {
    const mocks = installAuditMocks({ role: 'OWNER' })
    server.use(http.post('*/quotes/:id/reject', () => HttpResponse.error()))

    const user = userEvent.setup()
    renderApp(`/quotes/${mocks.detail.quote.id}`)

    const rejectButton = await screen.findByRole('button', { name: 'Reprovar' })
    await waitFor(() => expect(rejectButton).toBeEnabled())
    await user.click(rejectButton)
    await user.type(await screen.findByLabelText(/motivo da reprovação/i), 'Motivo de teste')
    await user.click(screen.getByRole('button', { name: 'Confirmar reprovação' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(/não foi possível registrar/i)
  })
})
