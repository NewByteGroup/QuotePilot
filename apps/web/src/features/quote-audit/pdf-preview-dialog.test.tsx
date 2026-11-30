import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { createMemoryRouter, RouterProvider } from 'react-router'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { buildInboxQuotes, sessionFixture } from '@/mocks/fixtures'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'
import { server } from '@/mocks/node'
import { renderApp } from '@/test/render'

import { QuoteAuditPage } from './quote-audit-page'

// RFQ #2481 (ready_to_send, pdfReady true) and #2480 (awaiting_review,
// pdfReady false) — the ids the inbox fixture derives deterministically.
const READY_QUOTE_ID = '9f0e8d7c-6b5a-4c3d-8e2f-000000000001'
const REVIEW_QUOTE_ID = '9f0e8d7c-6b5a-4c3d-8e2f-000000000002'

// jsdom does not implement URL.createObjectURL/revokeObjectURL, so the test
// doubles stand in: creation hands out sequential blob: urls and revocation
// only records the call. The zero-parameter implementations are still
// assignable to the real signatures and vi.fn records the actual arguments.
let objectUrlCounter = 0
const createObjectURLMock = vi.fn(() => `blob:pdf-preview-${++objectUrlCounter}`)
const revokeObjectURLMock = vi.fn(() => {})
URL.createObjectURL = createObjectURLMock
URL.revokeObjectURL = revokeObjectURLMock

beforeEach(() => {
  objectUrlCounter = 0
  createObjectURLMock.mockClear()
  revokeObjectURLMock.mockClear()
})

function pdfBytesResponse(): Response {
  return new Response(new TextEncoder().encode('%PDF-1.4 test bytes'), {
    status: 200,
    headers: { 'Content-Type': 'application/pdf' },
  })
}

function objectViewer(dialog: HTMLElement): HTMLObjectElement {
  const viewer = dialog.querySelector('object')
  if (!viewer) throw new Error('Expected an object viewer inside the dialog')
  return viewer
}

function renderQuoteAuditRoute(quoteId: string) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['session'], sessionFixture)
  const router = createMemoryRouter([{ path: '/quotes/:quoteId', element: <QuoteAuditPage /> }], {
    initialEntries: [`/quotes/${quoteId}`],
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>,
  )
  return router
}

describe('quote PDF preview', () => {
  it('shows the Visualizar PDF button when the render is ready', async () => {
    renderApp(`/quotes/${READY_QUOTE_ID}`)

    expect(await screen.findByRole('button', { name: 'Visualizar PDF' })).toBeInTheDocument()
  })

  it('hides the Visualizar PDF button while the render is not ready', async () => {
    renderApp(`/quotes/${REVIEW_QUOTE_ID}`)

    expect(
      await screen.findByRole('heading', { name: /RFQ #2480 · Verde Agro/ }),
    ).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Visualizar PDF' })).not.toBeInTheDocument()
  })

  it('opens the dialog with a loading state and then the object viewer', async () => {
    // The gate promise is created up front, so releasing it never races the
    // request: the loading assertion is deterministic however fast MSW answers.
    let releasePdf!: (response: Response) => void
    const pdfGate = new Promise<Response>((resolve) => {
      releasePdf = resolve
    })
    server.use(http.get(`*/v1/quotes/${READY_QUOTE_ID}/pdf`, () => pdfGate))
    const user = userEvent.setup()
    renderApp(`/quotes/${READY_QUOTE_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Visualizar PDF' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('Cotação #2481')).toBeInTheDocument()
    expect(within(dialog).getByText('Carregando PDF…')).toBeInTheDocument()
    expect(dialog.querySelector('object')).toBeNull()

    releasePdf(pdfBytesResponse())

    const viewer = await waitFor(() => objectViewer(dialog))
    expect(viewer).toHaveAttribute('type', 'application/pdf')
    expect(viewer.getAttribute('data')).toMatch(/^blob:/)
    expect(within(dialog).queryByText('Carregando PDF…')).not.toBeInTheDocument()
  })

  it('closes the preview when navigating to another quote on the same route', async () => {
    const router = renderQuoteAuditRoute(READY_QUOTE_ID)
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Visualizar PDF' }))
    expect(await screen.findByRole('dialog')).toBeInTheDocument()

    await act(async () => {
      await router.navigate(`/quotes/${REVIEW_QUOTE_ID}`)
    })

    expect(
      await screen.findByRole('heading', { name: /RFQ #2480 · Verde Agro/ }),
    ).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })

  it.each([404, 409])(
    'shows a pt-BR error message when the pdf fetch fails with %i',
    async (status) => {
      server.use(
        http.get(`*/v1/quotes/${READY_QUOTE_ID}/pdf`, () =>
          HttpResponse.json({ error: 'quote_not_rendered', message: 'render missing' }, { status }),
        ),
      )
      const user = userEvent.setup()
      renderApp(`/quotes/${READY_QUOTE_ID}`)

      await user.click(await screen.findByRole('button', { name: 'Visualizar PDF' }))

      expect(await screen.findByRole('alert')).toHaveTextContent(
        'Não foi possível carregar o PDF. Tente de novo.',
      )
    },
  )

  it('refetches the pdf when the retry button is clicked', async () => {
    let attempts = 0
    server.use(
      http.get(`*/v1/quotes/${READY_QUOTE_ID}/pdf`, () => {
        attempts += 1
        if (attempts === 1) {
          return HttpResponse.json(
            { error: 'quote_not_rendered', message: 'render missing' },
            { status: 409 },
          )
        }
        return pdfBytesResponse()
      }),
    )
    const user = userEvent.setup()
    renderApp(`/quotes/${READY_QUOTE_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Visualizar PDF' }))
    const dialog = await screen.findByRole('dialog')
    expect(await screen.findByRole('alert')).toHaveTextContent('Não foi possível carregar o PDF')

    await user.click(within(dialog).getByRole('button', { name: 'Tentar novamente' }))

    await waitFor(() => objectViewer(dialog))
    expect(attempts).toBe(2)
  })

  it('revokes the object url when the dialog closes', async () => {
    const user = userEvent.setup()
    renderApp(`/quotes/${READY_QUOTE_ID}`)

    await user.click(await screen.findByRole('button', { name: 'Visualizar PDF' }))
    const dialog = await screen.findByRole('dialog')
    const viewer = await waitFor(() => objectViewer(dialog))
    const objectUrl = viewer.getAttribute('data')

    await user.click(within(dialog).getByRole('button', { name: 'Fechar' }))

    await waitFor(() => expect(revokeObjectURLMock).toHaveBeenCalledWith(objectUrl))
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
  })
})

function mixedAttachmentsDetail(): CoreSchemas['QuoteDetail'] {
  const quote = buildInboxQuotes(new Date('2026-01-01T12:00:00Z'))[0]
  const detail = buildQuoteDetail(quote, sessionFixture.organization)
  detail.email.attachments = [
    {
      id: '00000000-0000-4000-8000-0000000000a1',
      fileName: 'packing-list.pdf',
      mimeType: 'application/pdf',
      sizeBytes: 1024,
    },
    {
      id: '00000000-0000-4000-8000-0000000000a5',
      fileName: 'documento-do-cliente',
      mimeType: 'Application/PDF ; charset=binary',
      sizeBytes: 1536,
    },
    {
      id: '00000000-0000-4000-8000-0000000000a2',
      fileName: 'foto-da-carga.png',
      mimeType: 'image/png',
      sizeBytes: 2048,
    },
    {
      id: '00000000-0000-4000-8000-0000000000a3',
      fileName: 'contrato.PDF',
      mimeType: null,
      sizeBytes: 3072,
    },
    {
      id: '00000000-0000-4000-8000-0000000000a4',
      fileName: 'planilha.xlsx',
      mimeType: null,
      sizeBytes: 4096,
    },
  ]
  return detail
}

function installMixedAttachments(): CoreSchemas['QuoteDetail'] {
  const detail = mixedAttachmentsDetail()
  server.use(
    http.get(`*/v1/quotes/${detail.quote.id}`, () => HttpResponse.json(detail)),
    http.get('*/v1/rfqs/:rfqId/attachments/:attachmentId/content', () => pdfBytesResponse()),
  )
  return detail
}

describe('attachment PDF preview', () => {
  it('makes only pdf attachments clickable, by mime type or extension', async () => {
    const detail = installMixedAttachments()
    renderApp(`/quotes/${detail.quote.id}`)

    expect(await screen.findByRole('button', { name: /packing-list\.pdf/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /documento-do-cliente/ })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /contrato\.PDF/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /foto-da-carga\.png/ })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /planilha\.xlsx/ })).not.toBeInTheDocument()
    expect(screen.getByText('foto-da-carga.png')).toBeInTheDocument()
    expect(screen.getByText('planilha.xlsx')).toBeInTheDocument()
  })

  it('opens the clicked attachment in the same dialog with its filename as title', async () => {
    const detail = installMixedAttachments()
    const user = userEvent.setup()
    renderApp(`/quotes/${detail.quote.id}`)

    await user.click(await screen.findByRole('button', { name: /packing-list\.pdf/ }))

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('packing-list.pdf')).toBeInTheDocument()
    const viewer = await waitFor(() => objectViewer(dialog))
    expect(viewer.getAttribute('data')).toMatch(/^blob:/)
    expect(viewer).toHaveAttribute('title', 'packing-list.pdf')
  })

  it('opens the attachment preview from the keyboard', async () => {
    const detail = installMixedAttachments()
    const user = userEvent.setup()
    renderApp(`/quotes/${detail.quote.id}`)

    ;(await screen.findByRole('button', { name: /contrato\.PDF/ })).focus()
    await user.keyboard('{Enter}')

    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('contrato.PDF')).toBeInTheDocument()
  })

  it('shows a pt-BR error message when the attachment fetch fails', async () => {
    const detail = installMixedAttachments()
    server.use(
      http.get('*/v1/rfqs/:rfqId/attachments/:attachmentId/content', () =>
        HttpResponse.json({ error: 'not_found', message: 'Attachment not found' }, { status: 404 }),
      ),
    )
    const user = userEvent.setup()
    renderApp(`/quotes/${detail.quote.id}`)

    await user.click(await screen.findByRole('button', { name: /packing-list\.pdf/ }))

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Não foi possível carregar o PDF. Tente de novo.',
    )
  })
})
