import { useId, useRef, useState, type FormEvent } from 'react'

import type { CoreSchemas } from '@/api/client'
import { QuoteEditError, useActiveOrgRole, useEditQuote } from '@/api/quote-edit'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { formatPriceLabel } from '@/lib/format'

import { parseDecimalInput } from './decimal-input'

type EditableLine = {
  lineItemId: string
  label: string
  currency: string
  initialAmount: string
}

type CanEditParams = {
  role: CoreSchemas['MembershipRole'] | null
  approval: CoreSchemas['QuoteApproval']
  sections: CoreSchemas['PriceSection'][]
}

const ALLOWED_ROLES = new Set<CoreSchemas['MembershipRole']>(['OWNER', 'PRICING_ANALYST'])
const BLOCKED_REASONS = new Set<CoreSchemas['ApprovalReadinessReason']>([
  'not_found',
  'superseded',
  'already_approved',
])

/**
 * Checks whether the current user and quote version are eligible for audited
 * manual line-amount editing. Fails closed for ADMIN and missing roles.
 */
function canEditQuote({ role, approval, sections }: CanEditParams): boolean {
  if (!role || !ALLOWED_ROLES.has(role)) return false
  if (approval.quoteVersionId === null || approval.sendState !== 'none') return false
  if (BLOCKED_REASONS.has(approval.readiness.reason)) return false
  return sections.some((section) => section.items.some((item) => item.lineItemId !== null))
}

function collectEditableLines(sections: CoreSchemas['PriceSection'][]): EditableLine[] {
  return sections.flatMap((section) =>
    section.items.flatMap((item) => {
      if (item.lineItemId === null) return []
      return [
        {
          lineItemId: item.lineItemId,
          label: formatPriceLabel(item.label),
          currency: item.amount.currency,
          initialAmount: item.amount.amount,
        },
      ]
    }),
  )
}

function buildInitialDrafts(lines: EditableLine[]): Record<string, string> {
  return Object.fromEntries(lines.map((line) => [line.lineItemId, line.initialAmount]))
}

function hasLineAmountChanged(parsedMinorUnits: bigint, initialAmount: string): boolean {
  const initialParsed = parseDecimalInput(initialAmount)
  return !initialParsed.ok || parsedMinorUnits !== initialParsed.minorUnits
}

function validateLineDrafts(
  lines: EditableLine[],
  drafts: Record<string, string>,
): { valid: true; edits: CoreSchemas['LineSellEdit'][] } | { valid: false; formError: string } {
  const edits: CoreSchemas['LineSellEdit'][] = []

  for (const line of lines) {
    const raw = drafts[line.lineItemId] ?? line.initialAmount
    const parsed = parseDecimalInput(raw)
    if (!parsed.ok) {
      return { valid: false, formError: 'Corrija os valores inválidos antes de salvar.' }
    }
    if (hasLineAmountChanged(parsed.minorUnits, line.initialAmount)) {
      edits.push({ line_item_id: line.lineItemId, amount: parsed.canonical })
    }
  }

  if (edits.length === 0) {
    return { valid: false, formError: 'Altere ao menos um valor antes de salvar.' }
  }
  return { valid: true, edits }
}

function buildEditRequestBody(
  edits: CoreSchemas['LineSellEdit'][],
  note: string,
): CoreSchemas['EditQuoteRequest'] {
  const trimmedNote = note.trim()
  return trimmedNote ? { edits, note: trimmedNote } : { edits }
}

function mapQuoteEditError(error: unknown): string {
  if (!(error instanceof QuoteEditError)) {
    return 'Não foi possível salvar a edição devido a um erro de comunicação ou servidor. Tente novamente.'
  }
  switch (error.code) {
    case 'quote_superseded':
      return 'Esta versão da cotação foi substituída por uma versão mais recente. Recarregamos os dados atuais — revise os valores antes de tentar novamente.'
    case 'quote_not_draft':
      return 'Esta cotação não está mais em rascunho (DRAFT) e não pode ser editada.'
    case 'validation_failed':
      return 'Os valores informados não passaram na validação do servidor. Confira os campos e tente novamente.'
    case 'forbidden':
      return 'Você não tem permissão para editar valores nesta organização.'
    case 'not_found':
      return 'Versão da cotação não encontrada. Recarregue a página para atualizar.'
    default:
      return 'Não foi possível salvar a edição devido a um erro de comunicação ou servidor. Tente novamente.'
  }
}

function EditConfirmationBanner({ created }: { created: CoreSchemas['EditQuoteResponse'] }) {
  return (
    <p
      role="status"
      className="order-last w-full basis-full rounded-md border border-emerald-200 bg-emerald-50 px-3 py-2 text-xs text-emerald-900"
    >
      {`Nova versão ${created.quote_number} (v${created.version}) criada como ${created.status} (rascunho). Aguarde o recálculo e o novo PDF antes de aprovar ou enviar.`}
    </p>
  )
}

type LineRowProps = {
  line: EditableLine
  value: string
  onChange: (next: string) => void
}

function EditQuoteLineRow({ line, value, onChange }: LineRowProps) {
  const inputId = useId()
  const parsed = parseDecimalInput(value)
  const lineError = 'error' in parsed ? parsed.error : null

  return (
    <div className="space-y-1">
      <div className="grid grid-cols-[1fr_auto_8.5rem] items-center gap-2">
        <label htmlFor={inputId} className="text-sm font-medium">
          {line.label}
        </label>
        <span className="text-muted-foreground font-mono text-xs">{line.currency}</span>
        <Input
          id={inputId}
          inputMode="decimal"
          value={value}
          aria-invalid={Boolean(lineError)}
          onChange={(event) => onChange(event.target.value)}
          className="text-right tabular-nums"
        />
      </div>
      {lineError ? <p className="text-right text-xs text-red-700">{lineError}</p> : null}
    </div>
  )
}

type EditQuoteDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  version: number | null
  lines: EditableLine[]
  drafts: Record<string, string>
  onDraftChange: (lineItemId: string, value: string) => void
  note: string
  onNoteChange: (value: string) => void
  formError: string | null
  submitError: string | null
  eligible: boolean
  isPending: boolean
  onSubmit: (event: FormEvent) => void
}

function EditQuoteDialog({
  open,
  onOpenChange,
  version,
  lines,
  drafts,
  onDraftChange,
  note,
  onNoteChange,
  formError,
  submitError,
  eligible,
  isPending,
  onSubmit,
}: EditQuoteDialogProps) {
  const noteId = useId()
  const versionLabel = version !== null ? `v${version}` : 'versão atual'

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <form onSubmit={onSubmit} className="space-y-4">
          <DialogHeader>
            <DialogTitle>Editar valores</DialogTitle>
            <DialogDescription>
              {`Editando ${versionLabel} na moeda original de venda de cada item.`}
            </DialogDescription>
          </DialogHeader>

          <p className="rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-xs text-amber-900">
            Salvar cria uma nova versão DRAFT recalculada com novo PDF e nunca aprova nem envia a
            cotação automaticamente.
          </p>

          <div className="max-h-72 space-y-3 overflow-y-auto pr-1">
            {lines.map((line) => (
              <EditQuoteLineRow
                key={line.lineItemId}
                line={line}
                value={drafts[line.lineItemId] ?? line.initialAmount}
                onChange={(next) => onDraftChange(line.lineItemId, next)}
              />
            ))}
          </div>

          <div className="space-y-1">
            <label htmlFor={noteId} className="text-sm font-medium">
              Nota interna (opcional)
            </label>
            <Input
              id={noteId}
              value={note}
              onChange={(event) => onNoteChange(event.target.value)}
              placeholder="Ex.: Ajuste comercial acordado"
            />
            <p className="text-muted-foreground text-xs">
              Anotação de auditoria interna — não é enviada ao cliente.
            </p>
          </div>

          {formError ? (
            <p role="alert" className="text-sm text-red-700">
              {formError}
            </p>
          ) : null}
          {submitError ? (
            <p role="alert" className="text-sm text-red-700">
              {submitError}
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
            <Button type="submit" disabled={isPending || !eligible}>
              {isPending ? 'Salvando…' : 'Salvar nova versão'}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

type QuoteEditActionProps = {
  rfqId: string
  approval: CoreSchemas['QuoteApproval']
  sections: CoreSchemas['PriceSection'][]
}

/**
 * Renders the audited "Editar valores" trigger, modal editor, and post-save
 * DRAFT confirmation banner for eligible OWNER / PRICING_ANALYST users.
 */
export function QuoteEditAction({ rfqId, approval, sections }: QuoteEditActionProps) {
  const role = useActiveOrgRole()
  const editQuote = useEditQuote(rfqId)
  const lines = collectEditableLines(sections)
  const eligible = canEditQuote({ role, approval, sections })

  const [open, setOpen] = useState(false)
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [note, setNote] = useState('')
  const [formError, setFormError] = useState<string | null>(null)
  const [submitError, setSubmitError] = useState<string | null>(null)
  const [lastCreated, setLastCreated] = useState<CoreSchemas['EditQuoteResponse'] | null>(null)
  const inFlightRef = useRef(false)

  function handleOpen() {
    setDrafts(buildInitialDrafts(lines))
    setNote('')
    setFormError(null)
    setSubmitError(null)
    editQuote.reset()
    setOpen(true)
  }

  function handleOpenChange(next: boolean) {
    if (!next && (editQuote.isPending || inFlightRef.current)) return
    setOpen(next)
    if (!next) {
      setFormError(null)
      setSubmitError(null)
      editQuote.reset()
    }
  }

  function handleDraftChange(lineItemId: string, value: string) {
    setDrafts((current) => ({ ...current, [lineItemId]: value }))
    setFormError(null)
    setSubmitError(null)
  }

  function handleSubmit(event: FormEvent) {
    event.preventDefault()
    if (inFlightRef.current || editQuote.isPending) return
    if (!eligible || approval.quoteVersionId === null) return

    const validation = validateLineDrafts(lines, drafts)
    if ('formError' in validation) {
      setFormError(validation.formError)
      return
    }

    inFlightRef.current = true
    editQuote.mutate(
      {
        quoteVersionId: approval.quoteVersionId,
        body: buildEditRequestBody(validation.edits, note),
      },
      {
        onSettled: () => {
          inFlightRef.current = false
        },
        onSuccess: (created) => {
          setOpen(false)
          setLastCreated(created)
        },
        onError: (error) => {
          setSubmitError(mapQuoteEditError(error))
        },
      },
    )
  }

  return (
    <>
      <Button type="button" variant="outline" disabled={!eligible} onClick={handleOpen}>
        Editar valores
      </Button>
      {lastCreated ? <EditConfirmationBanner created={lastCreated} /> : null}
      <EditQuoteDialog
        open={open}
        onOpenChange={handleOpenChange}
        version={approval.version}
        lines={lines}
        drafts={drafts}
        onDraftChange={handleDraftChange}
        note={note}
        onNoteChange={setNote}
        formError={formError}
        submitError={submitError}
        eligible={eligible}
        isPending={editQuote.isPending}
        onSubmit={handleSubmit}
      />
    </>
  )
}
