import { screen } from '@testing-library/react'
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

function useCoreFixture(
  path: string,
  payload: CoreSchemas['InboxQuotePage'] | CoreSchemas['QuoteDetail'],
) {
  server.use(http.get(`*/v1/${path}`, () => HttpResponse.json(payload)))
}

describe('core nullable quote render regression', () => {
  it('renders an inbox quote with null route and equipment', async () => {
    useCoreFixture('inbox/quotes', nullableInboxFixture())

    renderApp('/')

    expect(await screen.findByText('Null Route Client')).toBeInTheDocument()
    expect(screen.getByText('Mostrando 1 de 1 cotações')).toBeInTheDocument()
  })

  it('renders the approval preview without nullable route, equipment or FX', async () => {
    const detail = nullableQuoteDetailFixture()
    useCoreFixture(`quotes/${detail.quote.id}`, detail)

    renderApp(`/quotes/${detail.quote.id}/aprovacao`)

    expect(await screen.findByText(/Rota não identificada/)).toBeInTheDocument()
    expect(screen.getByText('Total da proposta')).toBeInTheDocument()
    expect(screen.getByRole('note', { name: 'Campos inferidos pelo agente' })).toHaveTextContent(
      'Synthetic inferred field: Synthetic inferred value',
    )
    expect(screen.queryByText('Câmbio aplicado')).not.toBeInTheDocument()
  })
})
