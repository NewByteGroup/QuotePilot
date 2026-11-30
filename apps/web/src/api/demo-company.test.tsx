import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, renderHook, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'

import { ORGANIZATIONS, sessionFixture } from '@/mocks/fixtures'
import { selectContractHandlers } from '@/mocks/handlers'
import { server } from '@/mocks/node'

import { useCompanyIdentity, useUpdateCompanyIdentity } from './queries'

vi.mock('@/lib/mock-flag', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/mock-flag')>()),
  HYBRID_MOCK_ENABLED: true,
}))

function wrapper(client: QueryClient) {
  return function Wrapper({ children }: { children: ReactNode }) {
    return <QueryClientProvider client={client}>{children}</QueryClientProvider>
  }
}

describe('hybrid demo company scoping', () => {
  it('isolates identity reads and writes by the session organization header', async () => {
    server.resetHandlers(...selectContractHandlers(false))
    const organizationA = {
      ...ORGANIZATIONS[0],
      id: 'aaaaaaaa-0000-4000-8000-aaaaaaaaaaaa',
    }
    const organizationB = {
      ...ORGANIZATIONS[0],
      id: 'bbbbbbbb-0000-4000-8000-bbbbbbbbbbbb',
    }
    const organizations = [organizationA, organizationB]
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Infinity } },
    })
    client.setQueryData(['session'], {
      ...sessionFixture,
      organization: organizationA,
      organizations,
    })
    const { result } = renderHook(
      () => ({ identity: useCompanyIdentity(), update: useUpdateCompanyIdentity() }),
      { wrapper: wrapper(client) },
    )

    await waitFor(() => expect(result.current.identity.isSuccess).toBe(true))
    const initialLegalName = result.current.identity.data?.legalName
    expect(initialLegalName).toBeTruthy()

    await act(async () => {
      await result.current.update.mutateAsync({ legalName: 'Synthetic Identity A' })
    })
    await waitFor(() =>
      expect(result.current.identity.data?.legalName).toBe('Synthetic Identity A'),
    )

    act(() => {
      client.setQueryData(['session'], {
        ...sessionFixture,
        organization: organizationB,
        organizations,
      })
    })
    await waitFor(() => expect(result.current.identity.data?.legalName).toBe(initialLegalName))

    client.removeQueries({ queryKey: ['company-identity', organizationA.id], exact: true })

    act(() => {
      client.setQueryData(['session'], {
        ...sessionFixture,
        organization: organizationA,
        organizations,
      })
    })
    await waitFor(() =>
      expect(result.current.identity.data?.legalName).toBe('Synthetic Identity A'),
    )
  })
})
