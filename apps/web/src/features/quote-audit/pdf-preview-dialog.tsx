import { useEffect, useRef } from 'react'

import { usePdfDocument, type PdfDocumentSource } from '@/api/queries'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'

type PdfPreviewDialogProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  source: PdfDocumentSource | null
}

// Wide modal for reading PDFs: the base dialog is sm:max-w-lg, far too narrow
// for a document. The body only mounts while open, so closing the dialog
// unmounts the viewer and revokes its object URL.
export function PdfPreviewDialog({ open, onOpenChange, title, source }: PdfPreviewDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="flex h-[calc(100dvh-4rem)] flex-col sm:max-w-5xl">
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription className="sr-only">
            Visualização do documento em PDF.
          </DialogDescription>
        </DialogHeader>
        {open && source ? <PdfPreviewBody source={source} title={title} /> : null}
      </DialogContent>
    </Dialog>
  )
}

function PdfPreviewBody({ source, title }: { source: PdfDocumentSource; title: string }) {
  const pdf = usePdfDocument(source)

  if (pdf.isError) {
    return (
      <div className="flex min-h-0 flex-1 items-center justify-center">
        <div className="space-y-3 text-center">
          <p
            role="alert"
            className="rounded-lg border border-red-200 bg-red-50 p-4 text-sm text-red-700"
          >
            Não foi possível carregar o PDF. Tente de novo.
          </p>
          <Button
            type="button"
            variant="outline"
            disabled={pdf.isRefetching}
            onClick={() => void pdf.refetch()}
          >
            Tentar novamente
          </Button>
        </div>
      </div>
    )
  }

  if (!pdf.data) {
    return (
      <div className="text-muted-foreground flex min-h-0 flex-1 items-center justify-center text-sm">
        Carregando PDF…
      </div>
    )
  }

  return <PdfViewer blob={pdf.data} title={title} />
}

// The object URL is an external resource, so the effect owns it end to end:
// it creates the URL, writes it straight onto the element (React never manages
// the `data` attribute — it is absent from the JSX) and revokes it in cleanup.
// StrictMode's setup/cleanup/re-setup cycle therefore always ends with a fresh
// live URL, and closing the dialog revokes the last one — blob memory is never
// retained after the modal closes.
function PdfViewer({ blob, title }: { blob: Blob; title: string }) {
  const objectRef = useRef<HTMLObjectElement>(null)

  useEffect(() => {
    const url = URL.createObjectURL(blob)
    objectRef.current?.setAttribute('data', url)
    return () => URL.revokeObjectURL(url)
  }, [blob])

  return (
    <object
      ref={objectRef}
      type="application/pdf"
      title={title}
      className="min-h-0 flex-1 rounded-md border bg-white"
    >
      <p className="text-muted-foreground text-sm">Seu navegador não exibe PDFs embutidos.</p>
    </object>
  )
}
