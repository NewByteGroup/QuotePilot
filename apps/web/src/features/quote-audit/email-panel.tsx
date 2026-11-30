import { Eye, FileText } from 'lucide-react'
import type { CoreSchemas } from '@/api/client'
import { Badge } from '@/components/ui/badge'
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { formatReceivedAt } from '@/features/inbox/format'
import { cn } from '@/lib/utils'

const HIGHLIGHT_STYLES: Record<CoreSchemas['EmailSegment']['highlight'], string> = {
  none: '',
  extracted: 'rounded bg-violet-50 px-1 py-0.5 text-violet-700',
  inferred: 'rounded bg-orange-50 px-1 py-0.5 text-orange-700',
}

function SectionLabel({ children }: { children: string }) {
  return (
    <p className="text-muted-foreground text-[11px] font-semibold tracking-wider uppercase">
      {children}
    </p>
  )
}

// PDFs open in the preview dialog. The declared MIME type wins when the mail
// carried one; it is attacker-controlled metadata never verified against the
// bytes, so when it is absent the filename extension is the fallback signal
// (the content endpoint serves whatever bytes exist either way).
function isPdfAttachment(attachment: CoreSchemas['EmailAttachment']): boolean {
  const mimeType = attachment.mimeType?.split(';', 1)[0].trim().toLowerCase()
  if (mimeType) return mimeType === 'application/pdf'
  return attachment.fileName.toLowerCase().endsWith('.pdf')
}

function AttachmentContent({ attachment }: { attachment: CoreSchemas['EmailAttachment'] }) {
  return (
    <>
      <FileText className="size-4 shrink-0 text-red-600" aria-hidden />
      <span className="leading-tight">
        <span className="block text-sm">{attachment.fileName}</span>
        <span className="text-muted-foreground block text-xs">
          {Math.round(attachment.sizeBytes / 1024)} KB
        </span>
      </span>
    </>
  )
}

type EmailPanelProps = {
  email: CoreSchemas['QuoteEmail']
  extraction: CoreSchemas['ExtractedField'][]
  now: Date
  onPreviewAttachment: (attachment: CoreSchemas['EmailAttachment']) => void
}

export function EmailPanel({ email, extraction, now, onPreviewAttachment }: EmailPanelProps) {
  return (
    <Card className="gap-0 rounded-lg py-0 shadow-none">
      <CardHeader className="flex flex-row items-center justify-between border-b px-4 py-4">
        <CardTitle className="text-base">E-mail original</CardTitle>
        <Badge variant="secondary" className="rounded-sm font-normal">
          thread do cliente
        </Badge>
      </CardHeader>
      <CardContent className="space-y-5 p-4">
        <dl className="grid grid-cols-[3.5rem_1fr] gap-y-1 border-b pb-4 text-sm">
          <dt className="text-muted-foreground text-xs leading-5">De</dt>
          <dd>{email.from}</dd>
          <dt className="text-muted-foreground text-xs leading-5">Para</dt>
          <dd>{email.to}</dd>
          <dt className="text-muted-foreground text-xs leading-5">Data</dt>
          <dd>{formatReceivedAt(email.receivedAt, now)}</dd>
        </dl>

        <div className="space-y-2.5 text-sm leading-7">
          {email.paragraphs.map((segments, index) => (
            <p key={index}>
              {segments.map((segment, segmentIndex) => (
                <span key={segmentIndex} className={cn(HIGHLIGHT_STYLES[segment.highlight])}>
                  {segment.text}
                </span>
              ))}
            </p>
          ))}
        </div>

        {email.attachments.length > 0 ? (
          <div className="space-y-2">
            <SectionLabel>Anexos</SectionLabel>
            {email.attachments.map((attachment) =>
              isPdfAttachment(attachment) ? (
                <button
                  key={attachment.id}
                  type="button"
                  onClick={() => onPreviewAttachment(attachment)}
                  className="hover:bg-muted focus-visible:ring-ring/50 flex w-full items-center gap-3 rounded-md border px-3 py-2 text-left transition-colors outline-none focus-visible:ring-2"
                >
                  <AttachmentContent attachment={attachment} />
                  <Eye aria-hidden className="text-muted-foreground ml-auto size-4 shrink-0" />
                </button>
              ) : (
                <div
                  key={attachment.id}
                  className="flex items-center gap-3 rounded-md border px-3 py-2"
                >
                  <AttachmentContent attachment={attachment} />
                </div>
              ),
            )}
          </div>
        ) : null}

        <div className="space-y-2">
          <SectionLabel>Extração do agente</SectionLabel>
          <ul aria-label="Extração do agente" className="divide-y rounded-md border text-sm">
            {extraction.map((field) => (
              <li key={field.label} className="flex items-center justify-between px-3 py-2">
                <span className="flex items-center gap-2">
                  <span
                    aria-hidden
                    className={cn(
                      'size-1.5 rounded-full',
                      field.inferred ? 'bg-orange-500' : 'bg-green-600',
                    )}
                  />
                  {field.label}
                </span>
                <span className={cn('font-medium', field.inferred && 'text-orange-700')}>
                  {field.value}
                </span>
              </li>
            ))}
          </ul>
        </div>
      </CardContent>
    </Card>
  )
}
