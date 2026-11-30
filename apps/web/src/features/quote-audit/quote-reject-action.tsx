import { useId, useRef, useState, type FormEvent, type RefObject } from 'react'

import type { CoreSchemas } from '@/api/client'
import { QuoteRejectError, useActiveOrgRole, useRejectQuote } from '@/api/quote-reject'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

// Core API restricts POST /quotes/{id}/reject to OWNER and PRICING_ANALYST (ADMIN may approve, not reject).
const REJECT_ALLOWED_ROLES: ReadonlySet<CoreSchemas['MembershipRole']> = new Set([
  'OWNER',
  'PRICING_ANALYST',
])

const NON_REJECTABLE_READINESS: ReadonlySet<CoreSchemas['ApprovalReadinessReason']> = new Set([
  'not_found',
  'superseded',
  'already_approved',
])

const REJECT_ERROR_MESSAGES: Partial<Record<CoreSchemas['ErrorCode'], string>> = {
  quote_superseded:
    'Esta versão da cotação foi substituída por uma versão mais recente. Os dados foram atualizados — revise a nova versão antes de reprovar.',
  quote_not_draft:
    'Esta versão não é mais um rascunho ativo e não pode ser reprovada. Os dados da cotação foram atualizados.',
  validation_failed:
    'Motivo inválido. Informe uma justificativa legível para registrar a reprovação.',
  forbidden: 'Você não tem permissão para reprovar cotações nesta organização.',
  not_found: 'Versão da cotação não encontrada para esta organização.',
}

type RejectedRecord = {
  versionId: string
  status: CoreSchemas['QuoteStatus']
  rejectedAt: string
  version: number | null
}

function canRejectQuote(
  role: CoreSchemas['MembershipRole'] | null,
  approval: CoreSchemas['QuoteApproval'],
  rejectedVersionId: string | null,
): boolean {
  if (!role || !REJECT_ALLOWED_ROLES.has(role)) return false
  if (!approval.quoteVersionId) return false
  if (approval.quoteVersionId === rejectedVersionId) return false
  if (approval.sendState !== 'none') return false
  return !NON_REJECTABLE_READINESS.has(approval.readiness.reason)
}

function formatRejectError(error: Error | null): string | null {
  if (!error) return null
  if (error instanceof QuoteRejectError && error.code) {
    const mapped = REJECT_ERROR_MESSAGES[error.code]
    if (mapped) return mapped
  }
  return 'Não foi possível registrar a reprovação. Tente novamente.'
}

function formatRejectedTimestamp(iso: string): string {
  return new Date(iso).toLocaleString('pt-BR', {
    day: '2-digit',
    month: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  })
}

function isConflictError(error: Error | null): boolean {
  return (
    error instanceof QuoteRejectError &&
    (error.code === 'quote_superseded' || error.code === 'quote_not_draft')
  )
}

function RejectedStatusBanner({ record }: { record: RejectedRecord }) {
  return (
    <p
      role="status"
      className="order-last basis-full rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900"
    >
      {`Reprovação auditada registrada para v${record.version ?? 1} (${record.status}) em ${formatRejectedTimestamp(record.rejectedAt)}. Nenhum e-mail foi enviado ao cliente.`}
    </p>
  )
}

type ReasonFieldProps = {
  textareaRef: RefObject<HTMLTextAreaElement | null>
  reason: string
  validationError: string | null
  onReasonChange: (value: string) => void
}

function QuoteRejectReasonField({
  textareaRef,
  reason,
  validationError,
  onReasonChange,
}: ReasonFieldProps) {
  const reasonId = useId()
  const errorId = useId()
  return (
    <div className="space-y-2">
      <label htmlFor={reasonId} className="block text-sm font-medium">
        Motivo da reprovação
      </label>
      <textarea
        ref={textareaRef}
        id={reasonId}
        name="reason"
        required
        rows={4}
        value={reason}
        aria-invalid={validationError ? 'true' : 'false'}
        aria-describedby={validationError ? errorId : undefined}
        placeholder="Descreva por que esta versão não deve ser enviada…"
        onChange={(event) => onReasonChange(event.target.value)}
        className="border-input bg-background focus-visible:ring-ring/50 aria-[invalid=true]:border-destructive w-full rounded-md border px-3 py-2 text-sm shadow-xs outline-none focus-visible:ring-2"
      />
      {validationError ? (
        <p id={errorId} role="alert" className="text-xs text-red-700">
          {validationError}
        </p>
      ) : null}
    </div>
  )
}

type QuoteRejectDialogProps = {
  open: boolean
  displayVersion: number | null
  reason: string
  validationError: string | null
  apiErrorMessage: string | null
  isPending: boolean
  isStaleConflict: boolean
  textareaRef: RefObject<HTMLTextAreaElement | null>
  onOpenChange: (next: boolean) => void
  onReasonChange: (value: string) => void
  onSubmit: (event: FormEvent) => void
}

function QuoteRejectDialog({
  open,
  displayVersion,
  reason,
  validationError,
  apiErrorMessage,
  isPending,
  isStaleConflict,
  textareaRef,
  onOpenChange,
  onReasonChange,
  onSubmit,
}: QuoteRejectDialogProps) {
  const title = displayVersion !== null ? `Reprovar cotação v${displayVersion}` : 'Reprovar cotação'
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={onSubmit} noValidate className="space-y-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            <DialogDescription>
              {`A reprovação registra uma decisão auditada para a versão v${displayVersion ?? 1}. Esta ação não exclui a cotação e não envia nenhum e-mail ao cliente.`}
            </DialogDescription>
          </DialogHeader>

          <QuoteRejectReasonField
            textareaRef={textareaRef}
            reason={reason}
            validationError={validationError}
            onReasonChange={onReasonChange}
          />

          {apiErrorMessage ? (
            <p
              role="alert"
              className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-xs text-red-700"
            >
              {apiErrorMessage}
            </p>
          ) : null}

          <DialogFooter>
            <Button
              type="button"
              variant="outline"
              disabled={isPending}
              onClick={() => onOpenChange(false)}
            >
              Cancelar
            </Button>
            <Button type="submit" variant="destructive" disabled={isPending || isStaleConflict}>
              {isPending ? 'Registrando…' : 'Confirmar reprovação'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

export type QuoteRejectActionProps = {
  rfqId: string
  approval: CoreSchemas['QuoteApproval']
}

/**
 * Audited rejection trigger, confirmation dialog, and post-rejection banner for
 * an eligible quote version.
 */
export function QuoteRejectAction({ rfqId, approval }: QuoteRejectActionProps) {
  const role = useActiveOrgRole()
  const rejectQuote = useRejectQuote(rfqId)
  const [open, setOpen] = useState(false)
  const [openedVersion, setOpenedVersion] = useState<{ id: string; number: number | null } | null>(
    null,
  )
  const [reason, setReason] = useState('')
  const [validationError, setValidationError] = useState<string | null>(null)
  const [rejectedRecord, setRejectedRecord] = useState<RejectedRecord | null>(null)
  const inFlightRef = useRef(false)
  const textareaRef = useRef<HTMLTextAreaElement | null>(null)

  const eligible = canRejectQuote(role, approval, rejectedRecord?.versionId ?? null)
  const isRejectedCurrentVersion =
    rejectedRecord !== null && rejectedRecord.versionId === approval.quoteVersionId
  const versionChangedWhileOpen =
    openedVersion !== null && approval.quoteVersionId !== openedVersion.id
  const isStaleConflict = isConflictError(rejectQuote.error) || versionChangedWhileOpen

  function resetDialogState(nextOpen: boolean) {
    setOpen(nextOpen)
    setReason('')
    setValidationError(null)
    rejectQuote.reset()
  }

  function handleOpenChange(next: boolean) {
    if (!next && (inFlightRef.current || rejectQuote.isPending)) return
    if (next) {
      if (!eligible || !approval.quoteVersionId) return
      setOpenedVersion({ id: approval.quoteVersionId, number: approval.version })
      resetDialogState(true)
      return
    }
    setOpenedVersion(null)
    resetDialogState(false)
  }

  function handleReasonChange(value: string) {
    setReason(value)
    if (validationError && value.trim().length > 0) setValidationError(null)
  }

  async function submitReject(versionId: string, trimmedReason: string) {
    inFlightRef.current = true
    try {
      const result = await rejectQuote.mutateAsync({
        quoteVersionId: versionId,
        reason: trimmedReason,
      })
      setRejectedRecord({
        versionId,
        status: result.status,
        rejectedAt: result.rejected_at,
        version: openedVersion?.number ?? approval.version,
      })
      setOpenedVersion(null)
      resetDialogState(false)
    } catch {
      // Mutation state surfaces the formatted error alert inside the dialog.
    } finally {
      inFlightRef.current = false
    }
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault()
    if (inFlightRef.current || rejectQuote.isPending || isStaleConflict) return
    const trimmed = reason.trim()
    if (!trimmed) {
      setValidationError('Informe o motivo da reprovação.')
      textareaRef.current?.focus()
      return
    }
    const versionId = openedVersion?.id ?? approval.quoteVersionId
    if (versionId) void submitReject(versionId, trimmed)
  }

  return (
    <>
      <Button
        type="button"
        variant="ghost"
        disabled={!eligible}
        onClick={() => handleOpenChange(true)}
      >
        Reprovar
      </Button>

      {isRejectedCurrentVersion ? <RejectedStatusBanner record={rejectedRecord} /> : null}

      <QuoteRejectDialog
        open={open}
        displayVersion={openedVersion?.number ?? approval.version}
        reason={reason}
        validationError={validationError}
        apiErrorMessage={formatRejectError(rejectQuote.error)}
        isPending={rejectQuote.isPending}
        isStaleConflict={isStaleConflict}
        textareaRef={textareaRef}
        onOpenChange={handleOpenChange}
        onReasonChange={handleReasonChange}
        onSubmit={handleSubmit}
      />
    </>
  )
}
