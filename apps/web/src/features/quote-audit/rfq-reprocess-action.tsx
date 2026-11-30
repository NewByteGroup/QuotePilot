import { RotateCw } from 'lucide-react'

import type { CoreSchemas } from '@/api/client'
import { useActiveOrgRole } from '@/api/quote-reject'
import { RfqReprocessError, useReprocessRfq } from '@/api/rfq-reprocess'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

// Mirrors core-api POST /v1/rfqs/{id}/reprocess RequireRole(OWNER, ADMIN, PRICING_ANALYST).
const REPROCESS_ALLOWED_ROLES: ReadonlySet<CoreSchemas['MembershipRole']> = new Set([
  'OWNER',
  'ADMIN',
  'PRICING_ANALYST',
])

const STAGE_LABELS: Record<CoreSchemas['ReprocessStage'], string> = {
  rfq_ingest: 'ingestão do e-mail',
  rfq_extract: 'extração de dados',
  rfq_fetch_rates: 'busca de tarifas',
  rfq_price: 'precificação',
  rfq_render: 'geração do PDF',
}

const REPROCESS_ERROR_MESSAGES: Record<string, string> = {
  rfq_not_parked:
    'Esta cotação não está mais aguardando revisão e não pode ser reprocessada agora. Os dados foram atualizados.',
  rfq_busy: 'A cotação já está em processamento. Aguarde alguns instantes e tente novamente.',
  forbidden: 'Você não tem permissão para reprocessar cotações nesta organização.',
  not_found: 'Cotação não encontrada para esta organização.',
}

/**
 * Reports whether the active user may reprocess this RFQ in its current state:
 * parked (`awaiting_review`, e.g. `NEEDS_REVIEW`/`FAILED`) or `ready_to_send`
 * awaiting its first PDF render (`quoteVersionId !== null && !pdfReady`).
 */
function canReprocessRfq(
  role: CoreSchemas['MembershipRole'] | null,
  quoteStatus: CoreSchemas['InboxQuoteStatus'],
  approval: CoreSchemas['QuoteApproval'],
): boolean {
  if (!role || !REPROCESS_ALLOWED_ROLES.has(role)) return false
  if (approval.sendState !== 'none') return false
  if (quoteStatus === 'awaiting_review') return true
  return quoteStatus === 'ready_to_send' && approval.quoteVersionId !== null && !approval.pdfReady
}

function formatReprocessError(error: Error | null): string | null {
  if (!error) return null
  if (error instanceof RfqReprocessError) {
    if (error.code === 'rate_limited') {
      return error.retryAfterSeconds
        ? `Reprocessamento recente em andamento. Aguarde ${error.retryAfterSeconds}s para tentar novamente.`
        : 'Reprocessamento recente em andamento. Aguarde alguns instantes para tentar novamente.'
    }
    if (error.code && REPROCESS_ERROR_MESSAGES[error.code]) {
      return REPROCESS_ERROR_MESSAGES[error.code]
    }
  }
  return 'Não foi possível iniciar o reprocessamento agora. Tente novamente em instantes.'
}

type RfqReprocessActionProps = {
  rfqId: string
  quoteStatus: CoreSchemas['InboxQuoteStatus']
  approval: CoreSchemas['QuoteApproval']
}

export function RfqReprocessAction({ rfqId, quoteStatus, approval }: RfqReprocessActionProps) {
  const role = useActiveOrgRole()
  const reprocess = useReprocessRfq(rfqId)
  const visible = canReprocessRfq(role, quoteStatus, approval)
  const successMessage = reprocess.data
    ? `Reprocessamento iniciado (etapa: ${STAGE_LABELS[reprocess.data.resumed_stage]}). Os dados serão atualizados em instantes.`
    : null
  const errorMessage = reprocess.isError ? formatReprocessError(reprocess.error) : null

  if (!visible && !successMessage && !errorMessage) return null

  return (
    <>
      {visible ? (
        <Button
          type="button"
          variant="outline"
          size="sm"
          disabled={reprocess.isPending}
          onClick={() => reprocess.mutate()}
        >
          <RotateCw aria-hidden className={cn(reprocess.isPending && 'animate-spin')} />
          {reprocess.isPending ? 'Reprocessando…' : 'Reprocessar cotação'}
        </Button>
      ) : null}
      {successMessage ? (
        <p role="status" className="basis-full text-xs text-green-700">
          {successMessage}
        </p>
      ) : null}
      {errorMessage ? (
        <p role="alert" className="basis-full text-xs text-red-700">
          {errorMessage}
        </p>
      ) : null}
    </>
  )
}
