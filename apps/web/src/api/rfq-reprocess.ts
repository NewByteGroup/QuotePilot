import { useMutation, useQueryClient } from '@tanstack/react-query'

import { coreClient, type CoreSchemas } from './client'
import { useSession } from './queries'

type ReprocessErrorBody = CoreSchemas['Error'] | CoreSchemas['ReprocessConflict']

export class RfqReprocessError extends Error {
  readonly status: number
  readonly code?: string
  readonly rfqStatus?: string
  readonly retryAfterSeconds?: number
  readonly detail?: string

  constructor(
    message: string,
    status: number,
    options: {
      code?: string
      rfqStatus?: string
      retryAfterSeconds?: number
      detail?: string
    } = {},
  ) {
    super(message)
    this.name = 'RfqReprocessError'
    this.status = status
    this.code = options.code
    this.rfqStatus = options.rfqStatus
    this.retryAfterSeconds = options.retryAfterSeconds
    this.detail = options.detail
  }
}

export function parseRetryAfter(headerValue: string | null): number | undefined {
  if (!headerValue) return undefined
  const trimmed = headerValue.trim()
  if (!/^\d+$/.test(trimmed)) return undefined
  const parsed = Number.parseInt(trimmed, 10)
  return parsed > 0 ? parsed : undefined
}

async function invalidateRfqQueries(
  queryClient: ReturnType<typeof useQueryClient>,
  organizationId: string | undefined,
  rfqId: string,
) {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: ['quote-detail', organizationId, rfqId] }),
    queryClient.invalidateQueries({ queryKey: ['inbox-quotes', organizationId] }),
  ])
}

function buildReprocessError(
  rfqId: string,
  status: number,
  error: ReprocessErrorBody | undefined,
  retryAfterHeader: string | null,
): RfqReprocessError {
  return new RfqReprocessError(
    error?.message ?? `POST /v1/rfqs/${rfqId}/reprocess failed (${status})`,
    status,
    {
      code: error?.error,
      rfqStatus: error && 'status' in error ? error.status : undefined,
      retryAfterSeconds: parseRetryAfter(retryAfterHeader),
      detail: error?.message,
    },
  )
}

async function postRfqReprocess(
  organizationId: string | undefined,
  rfqId: string,
): Promise<CoreSchemas['ReprocessRfqResponse']> {
  if (!organizationId) {
    throw new RfqReprocessError('Missing active organization', 400, {
      code: 'missing_organization',
    })
  }
  const { data, error, response } = await coreClient.POST('/v1/rfqs/{id}/reprocess', {
    params: {
      header: { 'X-Organization-Id': organizationId },
      path: { id: rfqId },
    },
  })
  if (!data) {
    throw buildReprocessError(rfqId, response.status, error, response.headers.get('Retry-After'))
  }
  return data
}

/**
 * Reprocesses a parked RFQ (`POST /v1/rfqs/{id}/reprocess`) from its earliest
 * missing pipeline checkpoint and refreshes quote detail and inbox caches.
 *
 * Example:
 *   const reprocess = useReprocessRfq(quote.id)
 *   reprocess.mutate()
 */
export function useReprocessRfq(rfqId: string) {
  const queryClient = useQueryClient()
  const organizationId = useSession().data?.organization.id

  return useMutation({
    mutationFn: () => postRfqReprocess(organizationId, rfqId),
    onMutate: () => ({ organizationId }),
    onSuccess: async (_data, _variables, scope) => {
      await invalidateRfqQueries(queryClient, scope?.organizationId ?? organizationId, rfqId)
    },
    onError: async (error, _variables, scope) => {
      if (!(error instanceof RfqReprocessError) || error.code !== 'rfq_not_parked') return
      await invalidateRfqQueries(queryClient, scope?.organizationId ?? organizationId, rfqId)
    },
  })
}
