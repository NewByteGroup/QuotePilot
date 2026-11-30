import { useMutation, useQueryClient } from '@tanstack/react-query'

import { useMe } from './auth'
import { coreClient, type CoreSchemas } from './client'
import { useSession } from './queries'

export class QuoteRejectError extends Error {
  readonly status: number
  readonly code?: CoreSchemas['ErrorCode']
  readonly detail?: string

  constructor(message: string, status: number, code?: CoreSchemas['ErrorCode'], detail?: string) {
    super(message)
    this.name = 'QuoteRejectError'
    this.status = status
    this.code = code
    this.detail = detail
  }
}

export type RejectQuoteInput = {
  quoteVersionId: string
  reason: string
}

/**
 * Resolves the signed-in user's role in the active organization, failing closed
 * (`null`) while profile/session queries load or when no membership matches.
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
  organizationId: string | undefined,
  rfqId: string,
) {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: ['quote-detail', organizationId, rfqId] }),
    queryClient.invalidateQueries({ queryKey: ['inbox-quotes', organizationId] }),
  ])
}

function buildRejectError(
  quoteVersionId: string,
  status: number,
  error?: CoreSchemas['Error'],
): QuoteRejectError {
  return new QuoteRejectError(
    error?.message ?? `POST /quotes/${quoteVersionId}/reject failed (${status})`,
    status,
    error?.error,
    error?.message,
  )
}

async function postQuoteReject(
  organizationId: string | undefined,
  { quoteVersionId, reason }: RejectQuoteInput,
): Promise<CoreSchemas['RejectQuoteResponse']> {
  if (!organizationId) {
    throw new QuoteRejectError('Missing active organization', 400, 'missing_organization')
  }
  const { data, error, response } = await coreClient.POST('/quotes/{id}/reject', {
    params: {
      header: { 'X-Organization-Id': organizationId },
      path: { id: quoteVersionId },
    },
    body: { reason: reason.trim() },
  })
  if (!data) throw buildRejectError(quoteVersionId, response.status, error)
  return data
}

/**
 * Rejects a quote version (`app.quotes.id`) with an audited reason and refreshes
 * quote detail and inbox caches on completion or version conflict.
 */
export function useRejectQuote(rfqId: string) {
  const queryClient = useQueryClient()
  const organizationId = useSession().data?.organization.id

  return useMutation({
    mutationFn: (input: RejectQuoteInput) => postQuoteReject(organizationId, input),
    onMutate: () => ({ organizationId }),
    onSuccess: async (_data, _variables, scope) => {
      await invalidateQuoteQueries(queryClient, scope?.organizationId ?? organizationId, rfqId)
    },
    onError: async (error, _variables, scope) => {
      if (!(error instanceof QuoteRejectError)) return
      if (error.code !== 'quote_superseded' && error.code !== 'quote_not_draft') return
      await invalidateQuoteQueries(queryClient, scope?.organizationId ?? organizationId, rfqId)
    },
  })
}
