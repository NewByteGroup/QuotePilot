import { http as untypedHttp, HttpResponse } from 'msw'
import { createOpenApiHttp } from 'openapi-msw'
import type { paths } from '@quotepilot/contracts/web-api'

import type { Schemas } from '@/api/client'
import { API_BASE_URL } from '@/api/client'

import {
  buildInboxQuotes,
  buildInboxSummary,
  countByStatus,
  ORGANIZATIONS,
  sessionFixture,
} from './fixtures'
import { buildQuoteDetail, mockQuotePdfReady } from './quote-detail-fixtures'

const http = createOpenApiHttp<paths>({ baseUrl: API_BASE_URL })

// A minimal valid one-page PDF (558 bytes): the preview dialog renders a real
// document in the browser demo and tests exercise actual binary bytes.
const MOCK_PDF_LITERAL =
  '%PDF-1.4\n1 0 obj\n<</Type/Catalog/Pages 2 0 R>>\nendobj\n2 0 obj\n<</Type/Pages/Kids[3 0 R]/Count 1>>\nendobj\n3 0 obj\n<</Type/Page/Parent 2 0 R/MediaBox[0 0 612 792]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>\nendobj\n4 0 obj\n<</Length 51>>\nstream\nBT /F1 18 Tf 72 720 Td (QuotePilot mock PDF) Tj ET\nendstream\nendobj\n5 0 obj\n<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>\nendobj\nxref\n0 6\n0000000000 65535 f \n0000000009 00000 n \n0000000054 00000 n \n0000000105 00000 n \n0000000217 00000 n \n0000000315 00000 n \ntrailer\n<</Size 6/Root 1 0 R>>\nstartxref\n378\n%%EOF\n'
const MOCK_PDF_BYTES = new TextEncoder().encode(MOCK_PDF_LITERAL)

// Binary bodies fight the typed response helper (the contract models
// `format: binary` as string), so the bytes go through response.untyped —
// same shape core-api streams: inline disposition plus the stored mime type.
function pdfFileResponse(fileName: string, mimeType: string): Response {
  return new Response(MOCK_PDF_BYTES, {
    status: 200,
    headers: {
      'Content-Type': mimeType,
      'Content-Disposition': `inline; filename="${fileName}"`,
    },
  })
}

function matchesSearch(quote: Schemas['InboxQuote'], search: string): boolean {
  const needle = search.trim().toLowerCase()
  if (!needle) return true
  const haystack = [String(quote.rfqNumber), quote.customerName, quote.subject]
  return haystack.some((value) => value.toLowerCase().includes(needle))
}

export function buildInboxQuotePage(
  all: Schemas['InboxQuote'][],
  now: Date,
  status: Schemas['QuoteStatus'] | undefined,
  search: string,
): Schemas['InboxQuotePage'] {
  const searched = all.filter((quote) => matchesSearch(quote, search))
  return {
    items: searched.filter((quote) => !status || quote.status === status),
    summary: buildInboxSummary(all, now),
    statusCounts: countByStatus(searched),
    refreshedAt: new Date(now.getTime() - 2 * 60_000).toISOString(),
  }
}

const STORAGE_PREFIX = 'quotepilot.mock.'

// Mock edits are kept in the browser so they survive a reload, like the real API would.
function loadState<T>(key: string, fallback: () => T): T {
  try {
    const stored = globalThis.localStorage?.getItem(STORAGE_PREFIX + key)
    return stored ? (JSON.parse(stored) as T) : fallback()
  } catch {
    return fallback()
  }
}

function saveState(key: string, value: unknown) {
  try {
    globalThis.localStorage?.setItem(STORAGE_PREFIX + key, JSON.stringify(value))
  } catch {
    // Storage full or unavailable: keep the change in memory only.
  }
}

function clearState() {
  const storage = globalThis.localStorage
  if (!storage) return
  Object.keys(storage)
    .filter((key) => key.startsWith(STORAGE_PREFIX))
    .forEach((key) => storage.removeItem(key))
}

const USER_LANGUAGES: Schemas['UserLanguage'][] = ['pt', 'en', 'es']

function buildSession(): Schemas['Session'] {
  return structuredClone(sessionFixture)
}

function isPrimary(organization: Schemas['SessionOrganization']): boolean {
  return organization.id === ORGANIZATIONS[0].id
}

// A session saved by an older mock may lack fields added later: fill them from the fixture.
export function loadSession(): Schemas['Session'] {
  const stored = loadState<Partial<Schemas['Session']>>('session', buildSession)
  const fallback = buildSession()
  const organizations = fallback.organizations
  const organization =
    organizations.find((item) => item.id === stored.organization?.id) ?? fallback.organization
  return {
    user: { ...fallback.user, ...stored.user },
    organization,
    organizations,
  }
}

let session = loadSession()

function setSession(next: Schemas['Session']) {
  session = next
  saveState('session', next)
}

// The second organization sees a smaller slice of the sample data.
function organizationQuotes(now: Date): Schemas['InboxQuote'][] {
  const all = buildInboxQuotes(now)
  return isPrimary(session.organization) ? all : all.filter((_, index) => index % 2 === 1)
}

export function resetMockState() {
  clearState()
  session = buildSession()
}

// Contract mock: lets web run without core-api (ADR-001, contracts first).
const coreWorkflowHandlers = [
  http.get('/v1/session', ({ response }) => response(200).json(session)),
  http.post('/v1/session/organization', async ({ request, response }) => {
    const { organizationId } = await request.json()
    const organization = session.organizations.find((item) => item.id === organizationId)
    if (!organization) {
      return response(404).json({ error: 'not_found', message: 'Organization not found' })
    }
    setSession({ ...session, organization })
    return response(200).json(session)
  }),
  http.patch('/v1/me/preferences', async ({ request, response }) => {
    const { name, language } = await request.json()
    if (language !== undefined && !USER_LANGUAGES.includes(language)) {
      return response(400).json({ error: 'bad_request', message: 'Unsupported language.' })
    }
    const trimmedName = name?.trim()
    if (trimmedName !== undefined && (trimmedName.length === 0 || trimmedName.length > 120)) {
      return response(400).json({
        error: 'bad_request',
        message: 'Name must have 1–120 chars.',
      })
    }
    setSession({
      ...session,
      user: {
        ...session.user,
        name: trimmedName ?? session.user.name,
        language: language ?? session.user.language,
      },
    })
    return response(200).json(session)
  }),
  http.get('/v1/inbox/quotes', ({ query, response }) => {
    const now = new Date()
    const status = query.get('status') as Schemas['QuoteStatus'] | null
    const page = buildInboxQuotePage(
      organizationQuotes(now),
      now,
      status ?? undefined,
      query.get('q') ?? '',
    )
    return response(200).json(page)
  }),
  http.get('/v1/quotes/{quoteId}', ({ params, response }) => {
    const quote = organizationQuotes(new Date()).find((item) => item.id === params.quoteId)
    if (!quote) {
      return response(404).json({ error: 'not_found', message: 'Quote not found' })
    }
    return response(200).json(buildQuoteDetail(quote, session.organization))
  }),
  http.post('/v1/rfqs/{id}/reprocess', ({ params, response }) => {
    const quote = organizationQuotes(new Date()).find((item) => item.id === params.id)
    if (!quote) {
      return response(404).json({ error: 'not_found', message: 'RFQ not found' })
    }
    if (quote.status === 'awaiting_review') {
      return response(202).json({ status: 'accepted', resumed_stage: 'rfq_price' })
    }
    const detail = buildQuoteDetail(quote, session.organization)
    if (
      quote.status === 'ready_to_send' &&
      detail.approval.quoteVersionId !== null &&
      !detail.approval.pdfReady
    ) {
      return response(202).json({ status: 'accepted', resumed_stage: 'rfq_render' })
    }
    return response(409).json({
      error: 'rfq_not_parked',
      message: 'RFQ is not parked',
      status: quote.status.toUpperCase(),
    })
  }),
  // Binary endpoints drop the contract wrapper (it models `format: binary` as
  // a JSON-string body type) and use plain MSW, same as the auth routes —
  // path params switch to MSW's `:param` syntax with the full API base URL.
  untypedHttp.get(`${API_BASE_URL}/v1/quotes/:quoteId/pdf`, ({ params }) => {
    const quote = organizationQuotes(new Date()).find((item) => item.id === params.quoteId)
    if (!quote) {
      return HttpResponse.json({ error: 'not_found', message: 'Quote not found' }, { status: 404 })
    }
    if (!mockQuotePdfReady(quote)) {
      return HttpResponse.json(
        { error: 'quote_not_rendered', message: 'The quote render has not landed yet' },
        { status: 409 },
      )
    }
    return pdfFileResponse(`${quote.rfqNumber}.pdf`, 'application/pdf')
  }),
  untypedHttp.get(
    `${API_BASE_URL}/v1/rfqs/:rfqId/attachments/:attachmentId/content`,
    ({ params }) => {
      const quote = organizationQuotes(new Date()).find((item) => item.id === params.rfqId)
      // The detail fixture is the only source of attachment rows the mock has:
      // an id it never issued is the same uniform 404 as an unknown RFQ.
      const attachment = quote
        ? buildQuoteDetail(quote, session.organization).email.attachments.find(
            (item) => item.id === params.attachmentId,
          )
        : undefined
      if (!attachment) {
        return HttpResponse.json(
          { error: 'not_found', message: 'Attachment not found' },
          { status: 404 },
        )
      }
      return pdfFileResponse(attachment.fileName, attachment.mimeType ?? 'application/octet-stream')
    },
  ),
]

/**
 * Selects which contract routes MSW owns.
 *
 * `true` mounts the mocked workflow — session, preferences, inbox, quote
 * detail, reprocess and the two binary document routes — for backend-less
 * frontend work. `false` mounts nothing: the whole request edge, settings
 * surfaces included, reaches the configured API.
 */
export function selectContractHandlers(coreMockEnabled: boolean) {
  return coreMockEnabled ? coreWorkflowHandlers : []
}
