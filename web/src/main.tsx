import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { QueryClientProvider } from '@tanstack/react-query'
import { RouterProvider } from '@tanstack/react-router'
import { createSession } from './infrastructure/session'
import { takeEmailedToken } from './infrastructure/navigation'
import { createAppRouter } from './app/router'
import { SessionProvider } from './app/runtime'
import { RecoveryBoundary } from './app/RecoveryBoundary'
import './styles.css'

// Emailed credentials leave the address bar before the router or any request
// can observe them.
takeEmailedToken()

const session = createSession()
const router = createAppRouter(session)
const container = document.getElementById('root')
if (!container) throw new Error('Application root missing.')
createRoot(container, { onCaughtError: () => {} }).render(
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
