import { ChevronLeft, FileText } from 'lucide-react'
import { useState } from 'react'
import { Link, useParams } from 'react-router'

import { useQuoteDetail, type PdfDocumentSource } from '@/api/queries'
import { Button } from '@/components/ui/button'
import { formatDuration, formatReceivedAt, minutesUntil } from '@/features/inbox/format'
import { StatusBadge } from '@/features/inbox/status-badge'
import { formatTime } from '@/lib/format'
import { cn } from '@/lib/utils'

import { EmailPanel } from './email-panel'
import { PdfPreviewDialog } from './pdf-preview-dialog'
import { PricePanel } from './price-panel'
import { RfqReprocessAction } from './rfq-reprocess-action'

const HIGH_PRIORITY_MINUTES = 90

function SlaBox({ dueAt, atRisk, now }: { dueAt: string; atRisk: boolean; now: Date }) {
  const minutesLeft = minutesUntil(dueAt, now)
  const high = atRisk || minutesLeft < HIGH_PRIORITY_MINUTES
  return (
    <div
      className={cn(
        'rounded-md border px-3 py-2 text-xs leading-relaxed',
        high ? 'border-red-300 bg-red-50 text-red-700' : 'bg-card text-muted-foreground',
      )}
    >
      <p>{`SLA: responder até ${formatTime(dueAt)}`}</p>
      <p>{`restam ${formatDuration(minutesLeft)} · prioridade ${high ? 'alta' : 'normal'}`}</p>
    </div>
  )
}

type PdfPreviewTarget = {
  source: PdfDocumentSource
  title: string
}

export function QuoteAuditPage() {
  const { quoteId = '' } = useParams()
  // Quote-to-quote navigation reuses this route component. Keying the view
  // remounts it, so an open PDF preview can never leak into the next quote.
  return <QuoteAuditView key={quoteId} quoteId={quoteId} />
}

function QuoteAuditView({ quoteId }: { quoteId: string }) {
  const detail = useQuoteDetail(quoteId)
  const [pdfPreview, setPdfPreview] = useState<PdfPreviewTarget | null>(null)
  const now = new Date()

  if (detail.isPending) {
    return <main className="text-muted-foreground flex-1 p-6 text-sm">Carregando cotação…</main>
  }

  if (detail.isError) {
    return (
      <main className="flex-1 space-y-3 p-6">
        <p
          role="alert"
          className="rounded-lg border border-red-200 bg-red-50 p-4 text-sm text-red-700"
        >
          Não foi possível carregar esta cotação.
        </p>
        <Link to="/" className="text-primary text-sm hover:underline">
          Voltar para a inbox
        </Link>
      </main>
    )
  }

  const { quote, email, extraction, pricing, approval } = detail.data
  return (
    <main className="min-w-0 flex-1 space-y-5 p-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="space-y-1">
          <div className="flex flex-wrap items-center gap-3">
            <Link
              to="/"
              aria-label="Voltar para a inbox"
              className="text-muted-foreground hover:text-foreground"
            >
              <ChevronLeft className="size-5" />
            </Link>
            <h1 className="text-2xl font-bold tracking-tight">
              RFQ #{quote.rfqNumber} · {quote.customerName}
            </h1>
            <StatusBadge status={quote.status} />
          </div>
          <p className="text-muted-foreground pl-8 text-sm">
            {`${quote.subject} · recebido ${formatReceivedAt(quote.receivedAt, now)}`}
          </p>
          <div className="flex flex-wrap items-center gap-3 pl-8">
            <Link
              to={`/quotes/${quote.id}/aprovacao`}
              className="text-primary text-sm hover:underline"
            >
              Ver e-mail de aprovação
            </Link>
            {approval.pdfReady ? (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() =>
                  setPdfPreview({
                    source: { kind: 'quote', quoteId: quote.id },
                    title: `Cotação #${quote.rfqNumber}`,
                  })
                }
              >
                <FileText aria-hidden />
                Visualizar PDF
              </Button>
            ) : null}
            <RfqReprocessAction rfqId={quote.id} quoteStatus={quote.status} approval={approval} />
          </div>
        </div>
        {quote.slaDueAt ? (
          <SlaBox dueAt={quote.slaDueAt} atRisk={quote.slaAtRisk} now={now} />
        ) : null}
      </header>

      <div className="grid items-start gap-4 xl:grid-cols-2">
        <EmailPanel
          email={email}
          extraction={extraction}
          now={now}
          onPreviewAttachment={(attachment) =>
            setPdfPreview({
              source: { kind: 'attachment', rfqId: quote.id, attachmentId: attachment.id },
              title: attachment.fileName,
            })
          }
        />
        <PricePanel key={quote.id} rfqId={quote.id} pricing={pricing} approval={approval} />
      </div>

      <PdfPreviewDialog
        open={pdfPreview !== null}
        onOpenChange={(open) => {
          if (!open) setPdfPreview(null)
        }}
        title={pdfPreview?.title ?? ''}
        source={pdfPreview?.source ?? null}
      />
    </main>
  )
}
