import { screen, within } from '@testing-library/react'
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
const PARTIAL_USD = { amount: '1150.00', currency: 'USD' }
const COMPLETE_USD = { amount: '1600.00', currency: 'USD' }

function usdWorkspaceFixture(withDisplay: boolean) {
  const quote: CoreSchemas['InboxQuote'] = {
    ...buildInboxQuotes(NOW)[0],
    customerName: 'USD Workspace Client',
    quoteVersionId: 'aaaaaaaa-1111-4111-8111-aaaaaaaaaaaa',
    estimatedTotal: PARTIAL_USD,
    usdTotal: withDisplay ? COMPLETE_USD : null,
  }
  const detail: CoreSchemas['QuoteDetail'] = buildQuoteDetail(quote, sessionFixture.organization)
  if (!detail.pricing) throw new Error('Expected a priced quote fixture')
  detail.pricing = {
    ...detail.pricing,
    sections: [
      {
        title: 'Taxas locais',
        source: null,
        note: null,
        items: [
          {
            label: 'Terminal',
            detail: 'THC',
            inferred: false,
            lineItemId: null,
            amount: { amount: '1400', currency: 'BRL' },
            usdAmount: withDisplay ? { amount: '280.00', currency: 'USD' } : null,
          },
        ],
      },
    ],
    usdDisplay: withDisplay
      ? {
          totalCost: { amount: '1450.00', currency: 'USD' },
          proposalTotal: COMPLETE_USD,
          margin: { amount: '150.00', currency: 'USD' },
          rates: [
            {
              source: 'PTAX',
              currency: 'USD',
              rateDate: '2026-03-13',
              rate: '5',
            },
          ],
        }
      : null,
  }
  return { quote, detail }
}

function installUsdFixture(withDisplay: boolean) {
  const { quote, detail } = usdWorkspaceFixture(withDisplay)
  server.use(
    http.get('*/v1/inbox/quotes', () =>
      HttpResponse.json(buildInboxQuotePage([quote], NOW, undefined, '')),
    ),
    http.get(`*/v1/quotes/${quote.id}`, () => HttpResponse.json(detail)),
  )
  return quote
}

describe('USD quote display', () => {
  it('uses the pinned USD view everywhere and keeps originals behind the audit toggle', async () => {
    installUsdFixture(true)
    const user = userEvent.setup()
    renderApp('/')

    expect(await screen.findByText('Equivalente em USD')).toBeInTheDocument()
    expect(screen.getByText(/US\$\s1\.600,00/)).toBeInTheDocument()
    expect(screen.queryByText(/US\$\s1\.150,00/)).not.toBeInTheDocument()

    await user.click(await screen.findByRole('link', { name: 'USD Workspace Client' }))

    expect(await screen.findByText('Valores equivalentes em USD')).toBeInTheDocument()
    expect(screen.getByText(/US\$\s1\.600,00/)).toBeInTheDocument()
    const usdFees = screen.getByRole('region', { name: 'Taxas locais' })
    expect(within(usdFees).getByText('Terminal')).toBeInTheDocument()
    expect(within(usdFees).getByText(/US\$\s280,00/)).toBeInTheDocument()
    expect(within(usdFees).queryByText(/R\$\s1\.400,00/)).not.toBeInTheDocument()
    expect(screen.getByText(/US\$\s1\.450,00/)).toBeInTheDocument()
    expect(screen.getByText(/US\$\s150,00/)).toBeInTheDocument()
    expect(screen.getByRole('list', { name: 'PTAX fixada para exibição' })).toHaveTextContent(
      'PTAX USD/BRL: 5,000000 · 13/03/2026',
    )

    await user.click(screen.getByRole('button', { name: 'Ver valores originais' }))
    const originalFees = screen.getByRole('region', { name: 'Taxas locais' })
    expect(within(originalFees).getByText(/R\$\s1\.400,00/)).toBeInTheDocument()
    expect(screen.getByText(/US\$\s1\.600,00/)).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: 'Ver e-mail de aprovação' }))
    expect(await screen.findByText('Total da proposta em USD')).toBeInTheDocument()
    expect(screen.getByText('Câmbio da precificação original')).toBeInTheDocument()
    expect(screen.getByText(/US\$\s1\.600,00/)).toBeInTheDocument()
    expect(screen.getByText('Margem líquida')).toBeInTheDocument()
    expect(screen.getByText(/US\$\s150,00/)).toBeInTheDocument()
    expect(screen.queryByText(/US\$\s1\.150,00/)).not.toBeInTheDocument()
  })

  it('never falls back to the old partial USD total when the complete display is absent', async () => {
    installUsdFixture(false)
    const user = userEvent.setup()
    renderApp('/')

    expect(await screen.findByText('USD indisponível')).toBeInTheDocument()
    expect(screen.queryByText(/US\$\s1\.150,00/)).not.toBeInTheDocument()

    await user.click(await screen.findByRole('link', { name: 'USD Workspace Client' }))

    expect(await screen.findByText('Equivalente em USD indisponível.')).toBeInTheDocument()
    expect(screen.queryByRole('region', { name: 'Taxas locais' })).not.toBeInTheDocument()
    expect(screen.queryByText(/US\$\s1\.150,00/)).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Ver valores originais' }))
    expect(
      within(screen.getByRole('region', { name: 'Taxas locais' })).getByText(/R\$\s1\.400,00/),
    ).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: 'Ver e-mail de aprovação' }))
    expect(await screen.findByText('Equivalente em USD indisponível')).toBeInTheDocument()
    expect(screen.queryByText('Margem líquida')).not.toBeInTheDocument()
    expect(screen.queryByText(/US\$\s1\.150,00/)).not.toBeInTheDocument()
  })
})
