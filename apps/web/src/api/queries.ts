import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { HYBRID_MOCK_ENABLED } from '@/lib/mock-flag'

import { coreClient, type CoreSchemas, type Schemas } from './client'

export type InboxFilters = {
  status?: CoreSchemas['InboxQuoteStatus']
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
      await queryClient.cancelQueries({ queryKey: ['session'], exact: true })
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
  const organizationId = useSession().data?.organization.id
  return useQuery({
    queryKey: ['inbox-quotes', organizationId, filters],
    queryFn: async () =>
      unwrap(
        'GET /v1/inbox/quotes',
        await coreClient.GET('/v1/inbox/quotes', {
          params: {
            header: { 'X-Organization-Id': organizationId },
            query: { status: filters.status, q: filters.q || undefined },
          },
        }),
      ),
    enabled: Boolean(organizationId),
  })
}

export function useQuoteDetail(quoteId: string) {
  const organizationId = useSession().data?.organization.id
  return useQuery({
    queryKey: ['quote-detail', organizationId, quoteId],
    queryFn: async () =>
      unwrap(
        `GET /v1/quotes/${quoteId}`,
        await coreClient.GET('/v1/quotes/{quoteId}', {
          params: {
            header: { 'X-Organization-Id': organizationId },
            path: { quoteId },
          },
        }),
      ),
    enabled: Boolean(organizationId && quoteId),
  })
}

function useDemoCompanyContext() {
  const organizationId = useSession().data?.organization.id
  return {
    organizationId,
    ready: !HYBRID_MOCK_ENABLED || Boolean(organizationId),
    headers:
      HYBRID_MOCK_ENABLED && organizationId ? { 'X-Organization-Id': organizationId } : undefined,
  }
}

export function useNetRateTables() {
  const { organizationId, ready, headers } = useDemoCompanyContext()
  return useQuery({
    queryKey: ['net-rate-tables', organizationId],
    queryFn: async () =>
      unwrap(
        'GET /v1/rates/net-rate-tables',
        await coreClient.GET('/v1/rates/net-rate-tables', { headers }),
      ),
    enabled: ready,
  })
}

export function usePricingRules() {
  const { organizationId, ready, headers } = useDemoCompanyContext()
  return useQuery({
    queryKey: [...PRICING_RULES_KEY, organizationId],
    queryFn: async () =>
      unwrap('GET /v1/pricing-rules', await coreClient.GET('/v1/pricing-rules', { headers })),
    enabled: ready,
  })
}

export function useAddRouteMargins() {
  const queryClient = useQueryClient()
  const { organizationId, headers } = useDemoCompanyContext()
  return useMutation({
    mutationFn: async (routes: Schemas['NewRouteMargin'][]) =>
      unwrap(
        'POST /v1/pricing-rules/route-margins',
        await coreClient.POST('/v1/pricing-rules/route-margins', { body: { routes }, headers }),
      ),
    onMutate: () => ({ organizationId }),
    onSuccess: (rules, _variables, scope) =>
      queryClient.setQueryData([...PRICING_RULES_KEY, scope?.organizationId], rules),
  })
}

export function useUpdatePricingAutomation() {
  const queryClient = useQueryClient()
  const { organizationId, headers } = useDemoCompanyContext()
  return useMutation({
    mutationFn: async ({ key, enabled }: { key: string; enabled: boolean }) =>
      unwrap(
        `PATCH /v1/pricing-rules/automations/${key}`,
        await coreClient.PATCH('/v1/pricing-rules/automations/{automationKey}', {
          params: { path: { automationKey: key } },
          body: { enabled },
          headers,
        }),
      ),
    onMutate: () => ({ organizationId }),
    onSuccess: (automation, _variables, scope) =>
      queryClient.setQueryData<Schemas['PricingRules']>(
        [...PRICING_RULES_KEY, scope?.organizationId],
        (rules) =>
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
  const { organizationId, ready, headers } = useDemoCompanyContext()
  return useQuery({
    queryKey: [...COMPANY_IDENTITY_KEY, organizationId],
    queryFn: async () =>
      unwrap(
        'GET /v1/organization/identity',
        await coreClient.GET('/v1/organization/identity', { headers }),
      ),
    enabled: enabled && ready,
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
  const { organizationId, headers } = useDemoCompanyContext()
  return useMutation({
    mutationFn: async (patch: Schemas['UpdateCompanyIdentityRequest']) =>
      unwrap(
        'PATCH /v1/organization/identity',
        await coreClient.PATCH('/v1/organization/identity', { body: patch, headers }),
      ),
    onMutate: () => ({ organizationId }),
    onSuccess: (identity, _variables, scope) =>
      queryClient.setQueryData([...COMPANY_IDENTITY_KEY, scope?.organizationId], identity),
  })
}

export function useUploadLetterheadLogo() {
  const queryClient = useQueryClient()
  const { organizationId, headers } = useDemoCompanyContext()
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
          headers,
        }),
      ),
    onMutate: () => ({ organizationId }),
    onSuccess: (identity, _variables, scope) =>
      queryClient.setQueryData([...COMPANY_IDENTITY_KEY, scope?.organizationId], identity),
  })
}

export function useRemoveLetterheadLogo() {
  const queryClient = useQueryClient()
  const { organizationId, headers } = useDemoCompanyContext()
  return useMutation({
    mutationFn: async () =>
      unwrap(
        'DELETE /v1/organization/identity/letterhead-logo',
        await coreClient.DELETE('/v1/organization/identity/letterhead-logo', { headers }),
      ),
    onMutate: () => ({ organizationId }),
    onSuccess: (identity, _variables, scope) =>
      queryClient.setQueryData([...COMPANY_IDENTITY_KEY, scope?.organizationId], identity),
  })
}
