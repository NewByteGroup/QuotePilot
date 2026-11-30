import type { CSSProperties, ReactNode } from 'react'
import { useRef, useState } from 'react'

import { useMe } from '@/api/auth'
import type { CoreSchemas } from '@/api/client'
import { QuoteApproveError, useActiveOrgRole, useApproveQuote } from '@/api/quote-approve'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { cn } from '@/lib/utils'

const ALLOWED_ROLES: ReadonlySet<CoreSchemas['MembershipRole']> = new Set([
  'OWNER',
  'ADMIN',
  'PRICING_ANALYST',
])

const FORBIDDEN_MESSAGE = 'Sem permissão para aprovar esta cotação.'
const NOT_FOUND_MESSAGE = 'Versão da cotação não encontrada. Recarregue a página e tente novamente.'

const READINESS_REASON_MESSAGES: Record<
  Exclude<CoreSchemas['ApprovalReadinessReason'], 'ok'>,
  string
> = {
  not_found: 'Nenhuma versão de cotação disponível para aprovação.',
  quote_not_rendered:
    'O PDF desta cotação ainda não foi gerado. Aguarde a renderização para aprovar.',
  superseded:
    'Esta versão da cotação foi substituída por uma versão mais recente. Recarregue para revisar.',
  already_approved: 'Esta versão da cotação já foi aprovada.',
  negative_margin: 'Margem negativa detectada. Ajuste os valores antes de aprovar.',
}

const ERROR_CODE_MESSAGES: Partial<Record<CoreSchemas['ErrorCode'], string>> = {
  quote_not_rendered: 'PDF ainda não está pronto — aguarde a geração do PDF e tente novamente.',
  quote_superseded:
    'Versão desatualizada — a cotação foi recarregada. Revise a versão atual antes de aprovar.',
  negative_margin: 'Margem negativa — ajuste os valores antes de aprovar.',
  quote_not_draft: 'Esta versão não pode mais ser aprovada — a cotação foi recarregada.',
  forbidden: FORBIDDEN_MESSAGE,
  not_found: NOT_FOUND_MESSAGE,
}

type SendNotice = {
  text: string
  isError: boolean
}

const SEND_STATE_NOTICES: Record<Exclude<CoreSchemas['QuoteSendState'], 'none'>, SendNotice> = {
  queued: {
    text: 'Aprovada · envio na fila. O e-mail com o PDF está em andamento.',
    isError: false,
  },
  sent: { text: 'Enviado ao cliente.', isError: false },
  failed: {
    text: 'Aprovada, mas o envio do e-mail falhou. Verifique o destinatário ou tente reenviar mais tarde.',
    isError: true,
  },
  unknown: {
    text: 'Aprovada · status de envio não confirmado. Atualize a página para verificar a entrega.',
    isError: false,
  },
}

function isAllowedRole(role: CoreSchemas['MembershipRole'] | null): boolean {
  return role !== null && ALLOWED_ROLES.has(role)
}

function disabledReasonText(
  approval: CoreSchemas['QuoteApproval'],
  hasRole: boolean,
  mePending: boolean,
  meError: boolean,
): string | null {
  if (approval.sendState !== 'none') return null
  if (mePending) return 'Verificando permissões de aprovação…'
  if (meError) return 'Não foi possível confirmar suas permissões para aprovar.'
  if (!hasRole) return 'Seu perfil não tem permissão para aprovar cotações.'
  if (approval.quoteVersionId === null) return READINESS_REASON_MESSAGES.not_found
  if (!approval.readiness.ready && approval.readiness.reason !== 'ok') {
    return READINESS_REASON_MESSAGES[approval.readiness.reason]
  }
  if (!approval.expectedRecipient) {
    return 'Destinatário do cliente ausente ou inválido. Verifique o e-mail de origem antes de enviar.'
  }
  return null
}

function sendStateNotice(
  sendState: CoreSchemas['QuoteSendState'],
  justApproved: boolean,
): SendNotice | null {
  if (sendState !== 'none') return SEND_STATE_NOTICES[sendState]
  return justApproved ? SEND_STATE_NOTICES.queued : null
}

function approveErrorMessage(error: unknown): string {
  if (!(error instanceof QuoteApproveError)) {
    return 'Não foi possível aprovar a cotação por erro de conexão. Tente novamente.'
  }
  const mapped = error.code ? ERROR_CODE_MESSAGES[error.code] : undefined
  if (mapped) return mapped
  if (error.status === 403) return FORBIDDEN_MESSAGE
  if (error.status === 404) return NOT_FOUND_MESSAGE
  return 'Não foi possível aprovar a cotação. Tente novamente.'
}

type ApproveFeedbackProps = {
  errorText: string | null
  notice: SendNotice | null
  disabledReason: string | null
}

function ApproveFeedback({ errorText, notice, disabledReason }: ApproveFeedbackProps) {
  return (
    <>
      {errorText ? (
        <p
          role="alert"
          className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
        >
          {errorText}
        </p>
      ) : null}
      {notice ? (
        <p
          role={notice.isError ? 'alert' : 'status'}
          className={cn(
            'rounded-md border px-3 py-2 text-xs',
            notice.isError
              ? 'border-red-200 bg-red-50 text-red-700'
              : 'border-border bg-muted/40 text-foreground',
          )}
        >
          {notice.text}
        </p>
      ) : null}
      {!notice && disabledReason ? (
        <p className="text-muted-foreground text-xs">{disabledReason}</p>
      ) : null}
    </>
  )
}

type ConfirmApproveDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  version: number | null
  recipient: string
  canApprove: boolean
  isPending: boolean
  onConfirm: () => void
}

function ConfirmApproveDialog({
  open,
  onOpenChange,
  version,
  recipient,
  canApprove,
  isPending,
  onConfirm,
}: ConfirmApproveDialogProps) {
  const versionLabel = version !== null ? `v${version}` : 'atual'
  return (
    <Dialog
      open={open}
      onOpenChange={(nextOpen) => {
        if (!nextOpen && isPending) return
        onOpenChange(nextOpen)
      }}
    >
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>Confirmar aprovação e envio</DialogTitle>
          <DialogDescription>
            {`Ao confirmar, a versão ${versionLabel} será aprovada e um e-mail real com o PDF em anexo será enviado para ${recipient} na thread original.`}
          </DialogDescription>
        </DialogHeader>

        <dl className="bg-muted/40 space-y-2 rounded-lg border p-3 text-sm">
          <div className="flex justify-between gap-4">
            <dt className="text-muted-foreground">Versão</dt>
            <dd className="font-semibold">{versionLabel}</dd>
          </div>
          <div className="flex justify-between gap-4">
            <dt className="text-muted-foreground">Destinatário</dt>
            <dd className="font-semibold break-all">{recipient}</dd>
          </div>
        </dl>

        <p className="rounded-md border border-amber-300 bg-amber-50 px-3 py-2 text-xs text-amber-800">
          Atenção: esta ação envia um e-mail real com o PDF anexado na thread original do cliente.
        </p>

        <DialogFooter>
          <Button
            type="button"
            variant="outline"
            autoFocus
            disabled={isPending}
            onClick={() => onOpenChange(false)}
          >
            Cancelar
          </Button>
          <Button type="button" disabled={isPending || !canApprove} onClick={onConfirm}>
            {isPending ? 'Aprovando…' : 'Confirmar e enviar'}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

export type QuoteApproveActionProps = {
  rfqId: string
  approval: CoreSchemas['QuoteApproval']
  buttonLabel?: string
  buttonClassName?: string
  buttonStyle?: CSSProperties
  actionsContainerClassName?: string
  leadingActions?: ReactNode
  trailingActions?: ReactNode
  footerNote?: ReactNode
}

/**
 * Shared quote approval action with role check, readiness guard, explicit confirmation
 * dialog, double-submit protection, and authoritative Core send-state/error feedback.
 */
export function QuoteApproveAction({
  rfqId,
  approval,
  buttonLabel = 'Aprovar e enviar',
  buttonClassName,
  buttonStyle,
  actionsContainerClassName = 'flex flex-wrap justify-end gap-2',
  leadingActions,
  trailingActions,
  footerNote,
}: QuoteApproveActionProps) {
  const me = useMe()
  const role = useActiveOrgRole()
  const approve = useApproveQuote(rfqId)
  const [dialogOpen, setDialogOpen] = useState(false)
  const [approvedVersionId, setApprovedVersionId] = useState<string | null>(null)
  const inFlightRef = useRef(false)

  const hasRole = isAllowedRole(role)
  const justApproved =
    approval.quoteVersionId !== null && approvedVersionId === approval.quoteVersionId
  const canApprove =
    hasRole &&
    approval.quoteVersionId !== null &&
    approval.readiness.ready &&
    Boolean(approval.expectedRecipient) &&
    approval.sendState === 'none' &&
    !justApproved &&
    !approve.isPending

  const notice = sendStateNotice(approval.sendState, justApproved)
  const disabledReason = disabledReasonText(approval, hasRole, me.isPending, me.isError)
  const errorText = approve.isError ? approveErrorMessage(approve.error) : null

  async function handleConfirm() {
    if (inFlightRef.current || !canApprove || !approval.quoteVersionId) return
    inFlightRef.current = true
    try {
      await approve.mutateAsync(approval.quoteVersionId)
      setApprovedVersionId(approval.quoteVersionId)
      setDialogOpen(false)
    } catch {
      setDialogOpen(false)
    } finally {
      inFlightRef.current = false
    }
  }

  return (
    <div className="space-y-3">
      <div className={actionsContainerClassName}>
        {leadingActions}
        <Button
          type="button"
          className={buttonClassName}
          style={buttonStyle}
          disabled={!canApprove}
          onClick={() => {
            approve.reset()
            setDialogOpen(true)
          }}
        >
          {approval.sendState === 'sent' ? 'Enviado' : buttonLabel}
        </Button>
        {trailingActions}
      </div>

      <ApproveFeedback
        errorText={errorText}
        notice={notice}
        disabledReason={canApprove ? null : disabledReason}
      />

      {footerNote}

      {approval.expectedRecipient ? (
        <ConfirmApproveDialog
          open={dialogOpen}
          onOpenChange={setDialogOpen}
          version={approval.version}
          recipient={approval.expectedRecipient}
          canApprove={canApprove}
          isPending={approve.isPending}
          onConfirm={handleConfirm}
        />
      ) : null}
    </div>
  )
}
