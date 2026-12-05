import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'

import { renderApp } from '@/test/render'
import { installNetRateTablesFixture, installPricingRulesFixture } from '@/test/settings-fixtures'

describe('Tarifas & regras', () => {
  it('lists net rate tables and switches tabs', async () => {
    installNetRateTablesFixture()
    renderApp('/tarifas')
    const user = userEvent.setup()

    expect(await screen.findByText('Maersk')).toBeInTheDocument()
    expect(screen.getByText('Processando 64%')).toBeInTheDocument()
    expect(screen.getByText('Expira em 2 dias')).toBeInTheDocument()
    expect(screen.getByText(/3 cotações usaram snapshot antigo/)).toBeInTheDocument()

    await user.click(screen.getByRole('link', { name: 'Identidade da empresa' }))
    expect(await screen.findByLabelText('CNPJ')).toHaveValue('12.345.678/0001-90')
  })

  it('toggles a pricing automation', async () => {
    installPricingRulesFixture()
    renderApp('/tarifas/regras')
    const user = userEvent.setup()

    expect(await screen.findByText('Markup mínimo por contêiner (USD)')).toBeInTheDocument()
    expect(screen.getByText(/US\$\s*400,00/)).toBeInTheDocument()

    const toggle = await screen.findByRole('switch', {
      name: 'Aprovar automaticamente se confiança ≥ 95%',
    })
    expect(toggle).toBeChecked()
    await user.click(toggle)
    await waitFor(() => expect(toggle).not.toBeChecked())
  })

  it('adds a route margin through the modal', async () => {
    installPricingRulesFixture()
    renderApp('/tarifas/regras')
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Adicionar rota' }))
    const dialog = await screen.findByRole('dialog', { name: 'Adicionar rota' })
    expect(
      within(dialog).getByText(/Margem vazia herda a margem padrão da rota/),
    ).toBeInTheDocument()
    await user.selectOptions(within(dialog).getByLabelText('Origem da rota 1'), 'CNNSA')
    await user.selectOptions(within(dialog).getByLabelText('Destino da rota 1'), 'BRSSZ')
    await user.type(within(dialog).getByLabelText('Margem da rota 1'), '10,5')
    await user.click(within(dialog).getByRole('button', { name: 'Salvar rotas' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    expect(screen.getByText('CNNSA → BRSSZ')).toBeInTheDocument()
    expect(screen.getByText('10,5%')).toBeInTheDocument()
  })

  it('uses the route default margin when the modal margin is blank', async () => {
    installPricingRulesFixture()
    renderApp('/tarifas/regras')
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Adicionar rota' }))
    const dialog = await screen.findByRole('dialog', { name: 'Adicionar rota' })
    await user.selectOptions(within(dialog).getByLabelText('Origem da rota 1'), 'CNNSA')
    await user.selectOptions(within(dialog).getByLabelText('Destino da rota 1'), 'BRSSZ')
    await user.click(within(dialog).getByRole('button', { name: 'Salvar rotas' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
    const row = screen.getByText('CNNSA → BRSSZ').closest('tr')
    if (!row) throw new Error('added route row not found')
    expect(within(row).getAllByText('12,0%')).toHaveLength(2)
    expect(within(row).getByText('Padrão')).toBeInTheDocument()
  })

  it('blocks a route whose origin equals its destination', async () => {
    installPricingRulesFixture()
    renderApp('/tarifas/regras')
    const user = userEvent.setup()

    await user.click(await screen.findByRole('button', { name: 'Adicionar rota' }))
    const dialog = await screen.findByRole('dialog', { name: 'Adicionar rota' })
    await user.selectOptions(within(dialog).getByLabelText('Origem da rota 1'), 'BRGRU')
    await user.selectOptions(within(dialog).getByLabelText('Destino da rota 1'), 'BRGRU')

    expect(within(dialog).getByRole('alert')).toHaveTextContent('Origem e destino iguais: BRGRU.')
    expect(within(dialog).getByRole('button', { name: 'Salvar rotas' })).toBeDisabled()

    await user.selectOptions(within(dialog).getByLabelText('Destino da rota 1'), 'BRSSZ')
    expect(within(dialog).queryByRole('alert')).not.toBeInTheDocument()
    expect(within(dialog).getByRole('button', { name: 'Salvar rotas' })).toBeEnabled()
  })
})
