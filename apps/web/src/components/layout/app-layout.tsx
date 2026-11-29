import { Outlet } from 'react-router'

import { useLogout } from '@/api/auth'
import { useCompanyIdentity, useInboxQuotes, useOpsConnectors, useSession } from '@/api/queries'
import { Button } from '@/components/ui/button'
import { CORE_MOCK_ENABLED } from '@/lib/mock-flag'

import { AppSidebar } from './app-sidebar'
import { MobileNav } from './mobile-nav'

export function AppLayout() {
  const session = useSession()
  const logout = useLogout()
  const identity = useCompanyIdentity(CORE_MOCK_ENABLED)
  const inbox = useInboxQuotes()
  const opsConnectors = useOpsConnectors()
  const counts = inbox.data?.statusCounts
  const pendingCount = counts ? counts.awaiting_review + counts.ready_to_send : undefined

  if (session.isError && !session.data) {
    return (
      <main className="p-6">
        <p role="alert">Não foi possível carregar a empresa da sua sessão.</p>
        <div className="mt-4 flex gap-2">
          <Button variant="outline" onClick={() => void session.refetch()}>
            Tentar novamente
          </Button>
          <Button variant="ghost" disabled={logout.isPending} onClick={() => logout.mutate()}>
            Sair
          </Button>
        </div>
      </main>
    )
  }

  return (
    <div className="flex min-h-svh">
      <AppSidebar
        session={session.data}
        identity={CORE_MOCK_ENABLED ? identity.data : undefined}
        inboxPendingCount={pendingCount}
        showOpsConsole={opsConnectors.isSuccess}
      />
      <div className="flex min-w-0 flex-1 flex-col">
        <MobileNav
          session={session.data}
          identity={CORE_MOCK_ENABLED ? identity.data : undefined}
          inboxPendingCount={pendingCount}
          showOpsConsole={opsConnectors.isSuccess}
        />
        <Outlet />
      </div>
    </div>
  )
}
