import { useMutation, useQueryClient } from '@tanstack/react-query'

import { useMe } from './auth'
import { coreClient, type CoreSchemas } from './client'
import { useSession } from './queries'

/**
 * Error raised when POST /quotes/{id}/approve fails with a non-2xx HTTP status.
 * Example: `if (err instanceof QuoteApproveError && err.code === 'quote_superseded') { ... }`
 */
export class QuoteApproveError extends Error {
  readonly status: number
  readonly code?: CoreSchemas['ErrorCode']
  readonly detail?: string

  constructor(status: number, code?: CoreSchemas['ErrorCode'], detail?: string) {
    super(detail ?? `Quote approval failed with status ${status}${code ? ` (${code})` : ''}`)
    this.name = 'QuoteApproveError'
    this.status = status
    this.code = code
    this.detail = detail
  }
}

/**
 * Returns the signed-in user's role in the active session organization, or null
 * while loading, unauthenticated, or missing a matching membership (fail-closed).
 * Example: `const role = useActiveOrgRole()`
 */
export function useActiveOrgRole(): CoreSchemas['MembershipRole'] | null {
  const me = useMe()
  const session = useSession()
  const organizationId = session.data?.organization.id
  if (!organizationId || !me.data) return null
  return me.data.memberships.find((m) => m.organization_id === organizationId)?.role ?? null
}

async function invalidateQuoteQueries(
  queryClient: ReturnType<typeof useQueryClient>,
  organizationId: string,
  rfqId: string,
) {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: ['quote-detail', organizationId, rfqId] }),
    queryClient.invalidateQueries({ queryKey: ['inbox-quotes', organizationId] }),
  ])
}

async function postApproveQuote(organizationId: string | undefined, quoteVersionId: string) {
  if (!organizationId) {
    throw new QuoteApproveError(400, 'missing_organization', 'Organização ativa indisponível.')
  }
  const { data, error, response } = await coreClient.POST('/quotes/{id}/approve', {
    params: {
      header: { 'X-Organization-Id': organizationId },
      path: { id: quoteVersionId },
    },
  })
  if (!response.ok || !data) {
    throw new QuoteApproveError(response.status, error?.error, error?.message)
  }
  return data
}

/**
 * Approves a specific quote version (never the RFQ UUID) in the active organization
 * and refreshes quote detail and inbox queries on 200 or stale-version conflicts.
 * Example: `const approve = useApproveQuote(rfqId); await approve.mutateAsync(quoteVersionId)`
 */
export function useApproveQuote(rfqId: string) {
  const queryClient = useQueryClient()
  const organizationId = useSession().data?.organization.id

  return useMutation({
    mutationFn: (quoteVersionId: string) => postApproveQuote(organizationId, quoteVersionId),
    onSuccess: async () => {
      if (organizationId) await invalidateQuoteQueries(queryClient, organizationId, rfqId)
    },
    onError: async (error) => {
      if (!organizationId || !(error instanceof QuoteApproveError)) return
      if (error.code === 'quote_superseded' || error.code === 'quote_not_draft') {
        await invalidateQuoteQueries(queryClient, organizationId, rfqId)
      }
    },
  })
}
