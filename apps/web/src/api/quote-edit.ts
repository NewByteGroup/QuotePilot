import { useMutation, useQueryClient } from '@tanstack/react-query'

import { useMe } from './auth'
import { coreClient, type CoreSchemas } from './client'
import { useSession } from './queries'

/**
 * Typed HTTP error returned by POST /quotes/{id}/edit so UI handlers can
 * branch on CoreSchemas['ErrorCode'] (e.g. quote_superseded, validation_failed).
 */
export class QuoteEditError extends Error {
  readonly status: number
  readonly code?: CoreSchemas['ErrorCode']
  readonly detail?: string

  constructor(message: string, status: number, code?: CoreSchemas['ErrorCode'], detail?: string) {
    super(message)
    this.name = 'QuoteEditError'
    this.status = status
    this.code = code
    this.detail = detail
  }
}

/**
 * Resolves the active user's membership role for the currently selected
 * organization, failing closed (null) while loading or when absent.
 */
export function useActiveOrgRole(): CoreSchemas['MembershipRole'] | null {
  const organizationId = useSession().data?.organization.id
  const me = useMe().data
  if (!organizationId || !me) return null
  return me.memberships.find((m) => m.organization_id === organizationId)?.role ?? null
}

export type EditQuoteInput = {
  quoteVersionId: string
  body: CoreSchemas['EditQuoteRequest']
}

async function postQuoteEdit(
  organizationId: string | undefined,
  { quoteVersionId, body }: EditQuoteInput,
): Promise<CoreSchemas['EditQuoteResponse']> {
  if (!organizationId) {
    throw new QuoteEditError('Organização ativa não encontrada.', 400, 'missing_organization')
  }
  const { data, error, response } = await coreClient.POST('/quotes/{id}/edit', {
    params: {
      header: { 'X-Organization-Id': organizationId },
      path: { id: quoteVersionId },
    },
    body,
  })
  if (error || !data) {
    throw new QuoteEditError(
      error?.message ?? `HTTP ${response.status}`,
      response.status,
      error?.error,
      error?.message,
    )
  }
  return data
}

/**
 * Mutation for audited manual sell-amount edits on a DRAFT quote version.
 * Creates a new DRAFT version on 201 and invalidates detail + inbox caches.
 */
export function useEditQuote(rfqId: string) {
  const queryClient = useQueryClient()
  const organizationId = useSession().data?.organization.id

  return useMutation({
    mutationFn: (input: EditQuoteInput) => postQuoteEdit(organizationId, input),
    onSuccess: async () => {
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['quote-detail', organizationId, rfqId] }),
        queryClient.invalidateQueries({ queryKey: ['inbox-quotes', organizationId] }),
      ])
    },
    onError: (error) => {
      if (error instanceof QuoteEditError && error.code === 'quote_superseded') {
        void queryClient.invalidateQueries({ queryKey: ['quote-detail', organizationId, rfqId] })
      }
    },
  })
}
