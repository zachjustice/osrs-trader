import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { isNotFound, isRedirect, RouterProvider } from '@tanstack/react-router'
import { createSession } from './infrastructure/session'
import {
  createReporter,
  installGlobalReporting,
} from './infrastructure/reporting'
import { createAppRouter, reportedRoute } from './app/router'
import { SessionProvider } from './app/runtime'
import { RecoveryBoundary } from './app/RecoveryBoundary'
import './styles.css'

// Supporting action UIs are staged separately. Do not retain an unusable
// emailed credential in the document URL or router while showing availability.
if (
  ['/verify-email', '/reset-password', '/change-email/confirm'].includes(
    location.pathname,
  ) &&
  location.hash
)
  history.replaceState(null, '', location.pathname + location.search)

const session = createSession()
const router = createAppRouter(session)
const reporter = createReporter({
  origin: location.origin,
  route: () => reportedRoute(router),
})
installGlobalReporting(window, reporter)
// Both boundaries show the recovery view; React would otherwise also log the
// raw exception to the console.
const rendering = (error: unknown) => {
  if (!isNotFound(error) && !isRedirect(error)) reporter.report('render', error)
}
const container = document.getElementById('root')
if (!container) throw new Error('Application root missing.')
createRoot(container, {
  onCaughtError: rendering,
  onUncaughtError: rendering,
}).render(
  <StrictMode>
    <SessionProvider value={session}>
      <QueryClientProvider client={session.queryClient}>
        <RecoveryBoundary
          retry={() => {
            session.retire()
            router.invalidate().catch(() => {})
          }}
        >
          <RouterProvider router={router} />
        </RecoveryBoundary>
      </QueryClientProvider>
    </SessionProvider>
  </StrictMode>,
)
