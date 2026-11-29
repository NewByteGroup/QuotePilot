import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { coreClient, type Schemas } from './client'

export type InboxFilters = {
  status?: Schemas['QuoteStatus']
  q?: string
}

type ApiResult<T> = { data?: T; error?: Schemas['Error'] }

function unwrap<T>(operation: string, { data, error }: ApiResult<T>): T {
  if (error || data === undefined) {
    throw new Error(`${operation} failed: ${error?.error} ${error?.message}`)
  }
  return data
}

const PRICING_RULES_KEY = ['pricing-rules']
const COMPANY_IDENTITY_KEY = ['company-identity']
export const OPS_QUARANTINE_PAGE_SIZE = 10

export function useSession() {
  return useQuery({
    queryKey: ['session'],
    queryFn: async () => unwrap('GET /v1/session', await coreClient.GET('/v1/session')),
  })
}

export function useSwitchOrganization(options: { onSwitched?: () => void } = {}) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (body: Schemas['SwitchOrganizationRequest']) =>
      unwrap(
        'POST /v1/session/organization',
        await coreClient.POST('/v1/session/organization', { body }),
      ),
    onSuccess: async (session) => {
      queryClient.setQueryData(['session'], session)
      // Everything else is scoped to the organization: drop it and refetch for the new one.
      await queryClient.resetQueries({
        predicate: (query) => query.queryKey[0] !== 'session',
      })
      options.onSwitched?.()
    },
  })
}

export function useUpdateUserPreferences() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (body: Schemas['UpdateUserPreferencesRequest']) =>
      unwrap('PATCH /v1/me/preferences', await coreClient.PATCH('/v1/me/preferences', { body })),
    onSuccess: (session) => queryClient.setQueryData(['session'], session),
  })
}

export function useInboxQuotes(filters: InboxFilters = {}) {
  return useQuery({
    queryKey: ['inbox-quotes', filters],
    queryFn: async () =>
      unwrap(
        'GET /v1/inbox/quotes',
        await coreClient.GET('/v1/inbox/quotes', {
          params: { query: { status: filters.status, q: filters.q || undefined } },
        }),
      ),
  })
}

export function useQuoteDetail(quoteId: string) {
  return useQuery({
    queryKey: ['quote-detail', quoteId],
    queryFn: async () =>
      unwrap(
        `GET /v1/quotes/${quoteId}`,
        await coreClient.GET('/v1/quotes/{quoteId}', { params: { path: { quoteId } } }),
      ),
  })
}

export function useNetRateTables() {
  return useQuery({
    queryKey: ['net-rate-tables'],
    queryFn: async () =>
      unwrap('GET /v1/rates/net-rate-tables', await coreClient.GET('/v1/rates/net-rate-tables')),
  })
}

export function usePricingRules() {
  return useQuery({
    queryKey: PRICING_RULES_KEY,
    queryFn: async () => unwrap('GET /v1/pricing-rules', await coreClient.GET('/v1/pricing-rules')),
  })
}

export function useAddRouteMargins() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (routes: Schemas['NewRouteMargin'][]) =>
      unwrap(
        'POST /v1/pricing-rules/route-margins',
        await coreClient.POST('/v1/pricing-rules/route-margins', { body: { routes } }),
      ),
    onSuccess: (rules) => queryClient.setQueryData(PRICING_RULES_KEY, rules),
  })
}

export function useUpdatePricingAutomation() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async ({ key, enabled }: { key: string; enabled: boolean }) =>
      unwrap(
        `PATCH /v1/pricing-rules/automations/${key}`,
        await coreClient.PATCH('/v1/pricing-rules/automations/{automationKey}', {
          params: { path: { automationKey: key } },
          body: { enabled },
        }),
      ),
    onSuccess: (automation) =>
      queryClient.setQueryData<Schemas['PricingRules']>(PRICING_RULES_KEY, (rules) =>
        rules
          ? {
              ...rules,
              automations: rules.automations.map((item) =>
                item.key === automation.key ? automation : item,
              ),
            }
          : rules,
      ),
  })
}

export function useCompanyIdentity(enabled = true) {
  return useQuery({
    queryKey: COMPANY_IDENTITY_KEY,
    queryFn: async () =>
      unwrap('GET /v1/organization/identity', await coreClient.GET('/v1/organization/identity')),
    enabled,
  })
}

export function useConnectorOverview() {
  return useQuery({
    queryKey: ['connector-overview'],
    queryFn: async () =>
      unwrap('GET /v1/connectors/overview', await coreClient.GET('/v1/connectors/overview')),
  })
}

export function useRepairOverview() {
  return useQuery({
    queryKey: ['repair-overview'],
    queryFn: async () =>
      unwrap('GET /v1/repairs/overview', await coreClient.GET('/v1/repairs/overview')),
  })
}

export function useOpsQuarantine(page: number) {
  return useQuery({
    queryKey: ['ops-quarantine', page],
    queryFn: async () =>
      unwrap(
        'GET /ops/quarantine',
        await coreClient.GET('/ops/quarantine', {
          params: {
            query: {
              limit: OPS_QUARANTINE_PAGE_SIZE,
              offset: page * OPS_QUARANTINE_PAGE_SIZE,
            },
          },
        }),
      ),
  })
}

export function useOpsConnectors() {
  return useQuery({
    queryKey: ['ops-connectors'],
    queryFn: async () => unwrap('GET /ops/connectors', await coreClient.GET('/ops/connectors')),
  })
}

export function useOpsHealingSessions() {
  return useQuery({
    queryKey: ['ops-healing'],
    queryFn: async () => unwrap('GET /ops/healing', await coreClient.GET('/ops/healing')),
  })
}

export function useUpdateCompanyIdentity() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (patch: Schemas['UpdateCompanyIdentityRequest']) =>
      unwrap(
        'PATCH /v1/organization/identity',
        await coreClient.PATCH('/v1/organization/identity', { body: patch }),
      ),
    onSuccess: (identity) => queryClient.setQueryData(COMPANY_IDENTITY_KEY, identity),
  })
}

export function useUploadLetterheadLogo() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async (file: File) =>
      unwrap(
        'PUT /v1/organization/identity/letterhead-logo',
        await coreClient.PUT('/v1/organization/identity/letterhead-logo', {
          // The generated type models `format: binary` as string; the serializer sends the File.
          body: { file: file as unknown as string },
          bodySerializer: (body) => {
            const form = new FormData()
            form.append('file', body.file)
            return form
          },
        }),
      ),
    onSuccess: (identity) => queryClient.setQueryData(COMPANY_IDENTITY_KEY, identity),
  })
}

export function useRemoveLetterheadLogo() {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: async () =>
      unwrap(
        'DELETE /v1/organization/identity/letterhead-logo',
        await coreClient.DELETE('/v1/organization/identity/letterhead-logo'),
      ),
    onSuccess: (identity) => queryClient.setQueryData(COMPANY_IDENTITY_KEY, identity),
  })
}
