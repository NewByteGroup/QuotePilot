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
import {
  addRouteMargins,
  applyIdentityUpdate,
  fileToDataUrl,
  LETTERHEAD_LOGO_MAX_BYTES,
  LETTERHEAD_LOGO_TYPES,
  buildCompanyIdentity,
  buildConnectorOverview,
  buildNetRateTablePage,
  buildPricingRules,
  buildRepairOverview,
} from './platform-fixtures'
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

// Private data lives per organization (RLS in the real API); public intelligence is shared.
type OrganizationState = {
  pricingRules: Schemas['PricingRules']
  companyIdentity: Schemas['CompanyIdentity']
}

function isPrimary(organization: Schemas['SessionOrganization']): boolean {
  return organization.id === ORGANIZATIONS[0].id
}

function loadOrganizationState(organization: Schemas['SessionOrganization']): OrganizationState {
  // The first organization keeps edits saved before data became per-organization.
  const legacy = <T>(key: string, build: () => T) =>
    isPrimary(organization) ? loadState(key, build) : build()
  return {
    pricingRules: loadState(`pricing-rules.${organization.id}`, () =>
      legacy('pricing-rules', buildPricingRules),
    ),
    companyIdentity: loadState(`company-identity.${organization.id}`, () =>
      legacy('company-identity', () => buildCompanyIdentity(organization)),
    ),
  }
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
const organizationStates = new Map<string, OrganizationState>()

function demoOrganization(request: Request): Schemas['SessionOrganization'] {
  const organizationId = request.headers.get('X-Organization-Id')
  return organizationId ? { ...ORGANIZATIONS[1], id: organizationId } : session.organization
}

function current(organization: Schemas['SessionOrganization']): OrganizationState {
  let state = organizationStates.get(organization.id)
  if (!state) {
    state = loadOrganizationState(organization)
    organizationStates.set(organization.id, state)
  }
  return state
}

function setPricingRules(
  organization: Schemas['SessionOrganization'],
  next: Schemas['PricingRules'],
) {
  current(organization).pricingRules = next
  saveState(`pricing-rules.${organization.id}`, next)
}

function setCompanyIdentity(
  organization: Schemas['SessionOrganization'],
  next: Schemas['CompanyIdentity'],
) {
  current(organization).companyIdentity = next
  saveState(`company-identity.${organization.id}`, next)
}

function setSession(next: Schemas['Session']) {
  session = next
  saveState('session', next)
}

// The second organization sees a smaller slice of the sample data.
function organizationQuotes(now: Date): Schemas['InboxQuote'][] {
  const all = buildInboxQuotes(now)
  return isPrimary(session.organization) ? all : all.filter((_, index) => index % 2 === 1)
}

function organizationNetRates(
  now: Date,
  organization: Schemas['SessionOrganization'],
): Schemas['NetRateTablePage'] {
  const page = buildNetRateTablePage(now)
  return isPrimary(organization) ? page : { items: page.items.slice(0, 3), staleQuoteCount: 0 }
}

export function resetMockState() {
  clearState()
  organizationStates.clear()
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

const remainingHandlers = [
  http.get('/v1/rates/net-rate-tables', ({ request, response }) =>
    response(200).json(organizationNetRates(new Date(), demoOrganization(request))),
  ),
  http.get('/v1/pricing-rules', ({ request, response }) =>
    response(200).json(current(demoOrganization(request)).pricingRules),
  ),
  http.post('/v1/pricing-rules/route-margins', async ({ request, response }) => {
    const organization = demoOrganization(request)
    const { routes } = await request.json()
    setPricingRules(organization, addRouteMargins(current(organization).pricingRules, routes))
    return response(200).json(current(organization).pricingRules)
  }),
  http.patch(
    '/v1/pricing-rules/automations/{automationKey}',
    async ({ params, request, response }) => {
      const organization = demoOrganization(request)
      const { enabled } = await request.json()
      const { pricingRules } = current(organization)
      const automation = pricingRules.automations.find((item) => item.key === params.automationKey)
      if (!automation) {
        return response(404).json({ error: 'not_found', message: 'Automation not found' })
      }
      const updated = { ...automation, enabled }
      setPricingRules(organization, {
        ...pricingRules,
        automations: pricingRules.automations.map((item) =>
          item.key === updated.key ? updated : item,
        ),
      })
      return response(200).json(updated)
    },
  ),
  http.get('/v1/organization/identity', ({ request, response }) =>
    response(200).json(current(demoOrganization(request)).companyIdentity),
  ),
  http.patch('/v1/organization/identity', async ({ request, response }) => {
    const organization = demoOrganization(request)
    const result = applyIdentityUpdate(current(organization).companyIdentity, await request.json())
    if ('error' in result) {
      return response(400).json({ error: 'bad_request', message: result.error })
    }
    setCompanyIdentity(organization, result.identity)
    return response(200).json(current(organization).companyIdentity)
  }),
  http.put('/v1/organization/identity/letterhead-logo', async ({ request, response }) => {
    const organization = demoOrganization(request)
    const file = (await request.formData()).get('file')
    if (!file || typeof file === 'string') {
      return response(400).json({ error: 'bad_request', message: 'file is required' })
    }
    if (!LETTERHEAD_LOGO_TYPES.includes(file.type) || file.size > LETTERHEAD_LOGO_MAX_BYTES) {
      return response(400).json({
        error: 'bad_request',
        message: 'PNG, JPEG or SVG up to 2 MB',
      })
    }
    setCompanyIdentity(organization, {
      ...current(organization).companyIdentity,
      letterheadLogoUrl: await fileToDataUrl(file),
    })
    return response(200).json(current(organization).companyIdentity)
  }),
  http.delete('/v1/organization/identity/letterhead-logo', ({ request, response }) => {
    const organization = demoOrganization(request)
    setCompanyIdentity(organization, {
      ...current(organization).companyIdentity,
      letterheadLogoUrl: null,
    })
    return response(200).json(current(organization).companyIdentity)
  }),
  http.get('/v1/connectors/overview', ({ response }) =>
    response(200).json(buildConnectorOverview(new Date())),
  ),
  http.get('/v1/repairs/overview', ({ response }) =>
    response(200).json(buildRepairOverview(new Date())),
  ),
]

/**
 * Selects which contract routes MSW owns.
 *
 * `true` mounts the whole demo contract. `false` is live-core mode: session,
 * organization switching, preferences, inbox and quote detail bypass MSW and
 * reach the configured API, while routes not yet available there remain mocked.
 * Example: `selectContractHandlers(false)` for a hybrid live-core deployment.
 */
export function selectContractHandlers(coreMockEnabled: boolean) {
  return coreMockEnabled ? [...coreWorkflowHandlers, ...remainingHandlers] : remainingHandlers
}
