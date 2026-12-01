import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render } from '@testing-library/react'
import { MemoryRouter } from 'react-router'

import { AppRoutes } from '@/App'

import { installCompanyIdentityFixture } from './settings-fixtures'

export function renderApp(path = '/') {
  // Every authed route mounts AppLayout, which always asks for the company
  // identity (sidebar card and letterhead color): install the canned endpoint
  // here so each test only opts in to the other surfaces it exercises.
  installCompanyIdentityFixture()
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>
        <AppRoutes />
      </MemoryRouter>
    </QueryClientProvider>,
  )
}
