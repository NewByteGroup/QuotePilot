import { Outlet } from 'react-router'

import { useCompanyIdentity, useInboxQuotes, useOpsConnectors, useSession } from '@/api/queries'
import { CORE_MOCK_ENABLED } from '@/lib/mock-flag'

import { AppSidebar } from './app-sidebar'
import { MobileNav } from './mobile-nav'

export function AppLayout() {
  const session = useSession()
  const identity = useCompanyIdentity(CORE_MOCK_ENABLED)
  const inbox = useInboxQuotes()
  const opsConnectors = useOpsConnectors()
  const counts = inbox.data?.statusCounts
  const pendingCount = counts ? counts.awaiting_review + counts.ready_to_send : undefined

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
