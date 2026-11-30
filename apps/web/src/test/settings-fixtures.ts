import { http as untypedHttp, HttpResponse } from 'msw'
import { createOpenApiHttp } from 'openapi-msw'
import type { paths } from '@quotepilot/contracts/web-api'

import type { Schemas } from '@/api/client'
import { API_BASE_URL } from '@/api/client'
import { loadSession } from '@/mocks/handlers'
import { server } from '@/mocks/node'
import {
  addRouteMargins,
  applyIdentityUpdate,
  buildCompanyIdentity,
  buildConnectorOverview,
  buildNetRateTablePage,
  buildPricingRules,
  buildRepairOverview,
  fileToDataUrl,
  LETTERHEAD_LOGO_MAX_BYTES,
  LETTERHEAD_LOGO_TYPES,
} from '@/mocks/platform-fixtures'

const http = createOpenApiHttp<paths>({ baseUrl: API_BASE_URL })

// Canned responses for the settings surfaces whose contract mock was deleted:
// the real backend owns these routes now, and tests opt in per endpoint via
// server.use so each one only sees the data its page actually renders.
// Organization scope follows the same rule the mock used: an explicit
// X-Organization-Id header wins, otherwise the current mock session's company.
function requestOrganization(request: Request): Schemas['SessionOrganization'] {
  const organizationId = request.headers.get('X-Organization-Id')
  const sessionOrganization = loadSession().organization
  return organizationId ? { ...sessionOrganization, id: organizationId } : sessionOrganization
}

export function installNetRateTablesFixture() {
  server.use(
    http.get('/v1/rates/net-rate-tables', ({ response }) =>
      response(200).json(buildNetRateTablePage(new Date())),
    ),
  )
}

export function installPricingRulesFixture() {
  const rules = new Map<string, Schemas['PricingRules']>()
  const current = (request: Request) => {
    const organization = requestOrganization(request)
    let state = rules.get(organization.id)
    if (!state) {
      state = buildPricingRules()
      rules.set(organization.id, state)
    }
    return state
  }
  server.use(
    http.get('/v1/pricing-rules', ({ request, response }) => response(200).json(current(request))),
    http.post('/v1/pricing-rules/route-margins', async ({ request, response }) => {
      const organization = requestOrganization(request)
      const { routes: added } = await request.json()
      const next = addRouteMargins(current(request), added)
      rules.set(organization.id, next)
      return response(200).json(next)
    }),
    http.patch(
      '/v1/pricing-rules/automations/{automationKey}',
      async ({ params, request, response }) => {
        const organization = requestOrganization(request)
        const { enabled } = await request.json()
        const state = current(request)
        const automation = state.automations.find((item) => item.key === params.automationKey)
        if (!automation) {
          return response(404).json({ error: 'not_found', message: 'Automation not found' })
        }
        const updated = { ...automation, enabled }
        rules.set(organization.id, {
          ...state,
          automations: state.automations.map((item) => (item.key === updated.key ? updated : item)),
        })
        return response(200).json(updated)
      },
    ),
  )
}

export function installCompanyIdentityFixture() {
  const identities = new Map<string, Schemas['CompanyIdentity']>()
  const current = (request: Request) => {
    const organization = requestOrganization(request)
    let identity = identities.get(organization.id)
    if (!identity) {
      identity = buildCompanyIdentity(organization)
      identities.set(organization.id, identity)
    }
    return identity
  }
  server.use(
    http.get('/v1/organization/identity', ({ request, response }) =>
      response(200).json(current(request)),
    ),
    http.patch('/v1/organization/identity', async ({ request, response }) => {
      const organization = requestOrganization(request)
      const result = applyIdentityUpdate(current(request), await request.json())
      if ('error' in result) {
        return response(400).json({ error: 'bad_request', message: result.error })
      }
      identities.set(organization.id, result.identity)
      return response(200).json(result.identity)
    }),
    // Multipart bodies fight the typed response helper (the contract models
    // `format: binary` as string), so the upload goes through plain MSW.
    untypedHttp.put(
      `${API_BASE_URL}/v1/organization/identity/letterhead-logo`,
      async ({ request }) => {
        const organization = requestOrganization(request)
        const file = (await request.formData()).get('file')
        if (!file || typeof file === 'string') {
          return HttpResponse.json(
            { error: 'bad_request', message: 'file is required' },
            { status: 400 },
          )
        }
        if (!LETTERHEAD_LOGO_TYPES.includes(file.type) || file.size > LETTERHEAD_LOGO_MAX_BYTES) {
          return HttpResponse.json(
            { error: 'bad_request', message: 'PNG, JPEG or SVG up to 2 MB' },
            { status: 400 },
          )
        }
        const identity = { ...current(request), letterheadLogoUrl: await fileToDataUrl(file) }
        identities.set(organization.id, identity)
        return HttpResponse.json(identity)
      },
    ),
    http.delete('/v1/organization/identity/letterhead-logo', ({ request, response }) => {
      const organization = requestOrganization(request)
      const identity = { ...current(request), letterheadLogoUrl: null }
      identities.set(organization.id, identity)
      return response(200).json(identity)
    }),
  )
}

export function installConnectorOverviewFixture() {
  server.use(
    http.get('/v1/connectors/overview', ({ response }) =>
      response(200).json(buildConnectorOverview(new Date())),
    ),
  )
}

export function installRepairOverviewFixture() {
  server.use(
    http.get('/v1/repairs/overview', ({ response }) =>
      response(200).json(buildRepairOverview(new Date())),
    ),
  )
}
