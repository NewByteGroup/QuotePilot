import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { describe, expect, it } from 'vitest'

import type { CoreSchemas } from '@/api/client'
import { buildInboxQuotes, sessionFixture } from '@/mocks/fixtures'
import { buildInboxQuotePage } from '@/mocks/handlers'
import { buildQuoteDetail } from '@/mocks/quote-detail-fixtures'
import { server } from '@/mocks/node'
import { renderApp } from '@/test/render'

const NOW = new Date('2026-01-01T12:00:00Z')

function nullableInboxFixture(): CoreSchemas['InboxQuotePage'] {
  const quote = buildInboxQuotes(NOW)[0]
  const page = buildInboxQuotePage([quote], NOW, undefined, '')
  return {
    ...page,
    items: [
      {
        ...quote,
        customerName: 'Null Route Client',
        route: null,
        equipment: null,
        estimatedTotal: null,
        confidencePercent: null,
        slaDueAt: null,
      },
    ],
  }
}

function nullableQuoteDetailFixture(): CoreSchemas['QuoteDetail'] {
  const quote = buildInboxQuotes(NOW)[0]
  const detail = buildQuoteDetail(quote, sessionFixture.organization)
  if (!detail.pricing) throw new Error('Expected a priced quote fixture')
  return {
    ...detail,
    quote: { ...quote, route: null, equipment: null },
    extraction: detail.extraction.map((field, index) => ({
      ...field,
      label: index === 0 ? 'Synthetic inferred field' : field.label,
      value: index === 0 ? 'Synthetic inferred value' : field.value,
      inferred: index === 0 ? true : field.inferred,
    })),
    pricing: { ...detail.pricing, fx: null },
  }
}

function installCoreFixture(
  path: string,
  payload: CoreSchemas['InboxQuotePage'] | CoreSchemas['QuoteDetail'],
) {
  server.use(http.get(`*/v1/${path}`, () => HttpResponse.json(payload)))
}

describe('core nullable quote render regression', () => {
  it('renders an inbox quote with null route and equipment', async () => {
    installCoreFixture('inbox/quotes', nullableInboxFixture())

    renderApp('/')

    expect(await screen.findByText('Null Route Client')).toBeInTheDocument()
    expect(screen.getByText('Mostrando 1 de 1 cotações')).toBeInTheDocument()
  })

  it('renders the approval preview without nullable route, equipment or FX', async () => {
    const detail = nullableQuoteDetailFixture()
    installCoreFixture(`quotes/${detail.quote.id}`, detail)

    renderApp(`/quotes/${detail.quote.id}/aprovacao`)

    expect(await screen.findByText(/Rota não identificada/)).toBeInTheDocument()
    expect(screen.getByText('Total da proposta em USD')).toBeInTheDocument()
    expect(screen.getByRole('note', { name: 'Campos inferidos pelo agente' })).toHaveTextContent(
      'Synthetic inferred field: Synthetic inferred value',
    )
    expect(screen.queryByText('Câmbio da precificação original')).not.toBeInTheDocument()
    expect(screen.queryByText(/recalcula se o câmbio variar/)).not.toBeInTheDocument()
  })

  it.each([
    ['Despacho aduaneiro (demo)', 'Despacho aduaneiro'],
    ['NLRTM BRSSZ doc fee demo', 'NLRTM BRSSZ doc fee'],
  ])('cleans the price label %s without rewriting the received email', async (label, expected) => {
    const detail = nullableQuoteDetailFixture()
    if (!detail.pricing) throw new Error('Expected a priced quote fixture')
    detail.pricing.sections.push({
      title: 'Despacho',
      source: null,
      note: null,
      items: [
        {
          label,
          detail: null,
          inferred: false,
          lineItemId: null,
          amount: { amount: '850.00', currency: 'BRL' },
        },
      ],
    })
    detail.email.paragraphs = [[{ text: label, highlight: 'none' }]]
    installCoreFixture(`quotes/${detail.quote.id}`, detail)

    const user = userEvent.setup()
    renderApp(`/quotes/${detail.quote.id}`)

    await user.click(await screen.findByRole('button', { name: 'Ver valores originais' }))
    expect(await screen.findByText(expected)).toBeInTheDocument()
    expect(screen.getByText(label)).toBeInTheDocument()
  })

  it('shows a session recovery instead of endless quote loading after a session 404', async () => {
    server.use(
      http.get('*/v1/session', () =>
        HttpResponse.json({ error: 'not_found', message: 'Session not found' }, { status: 404 }),
      ),
    )

    renderApp('/quotes/aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa')

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Não foi possível carregar a empresa da sua sessão.',
    )
    expect(screen.getByRole('button', { name: 'Tentar novamente' })).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Sair' })).toBeInTheDocument()
    expect(screen.queryByText('Carregando cotação…')).not.toBeInTheDocument()
  })
})
