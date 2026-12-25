import {
  Link,
  Navigate,
  Outlet,
  useRouteContext,
  useRouter,
  useRouterState,
} from '@tanstack/react-router'
import { useIdentity, useSession } from './runtime'
import { Button } from '../ui/Button'
import { Notice } from '../ui/Notice'
import { crossesAuthorizationBoundary } from '../infrastructure/navigation'
import { BrowserLifecycle } from '../infrastructure/BrowserLifecycle'
import { VerificationRequired } from '../features/access/Verification'

const homeSections = [
  ['install', 'Install'],
  ['pricing', 'Membership'],
  ['help', 'Help'],
] as const

export function Shell() {
  const session = useSession()
  const state = useIdentity()
  const router = useRouter()
  const { loadDocument } = useRouteContext({ from: '__root__' })
  const location = useRouterState({ select: (router) => router.location })
  const personal = [
    '/account',
    '/account/email',
    '/account/password',
    '/account/profile',
    '/account/identity',
    '/account/sessions',
    '/account/devices',
    '/history',
    '/authorize',
    '/characters/confirm',
  ].includes(location.pathname)
  const verified = ['/history', '/authorize', '/characters/confirm'].includes(
    location.pathname,
  )
  // The Session publishes a failed sign-out, which renders the retry.
  function signOut() {
    session.signOut().then(
      () => loadDocument('/login'),
      () => {},
    )
  }
  return (
    <div className="site-shell">
      <BrowserLifecycle session={session} />
      <a className="skip-link" href="#main">
        Skip to content
      </a>
      <header className="site-header">
        <Link
          to="/"
          referrerPolicy="no-referrer"
          reloadDocument={crossesAuthorizationBoundary(location.pathname, '/')}
          className="brand"
          aria-label="QFA Home"
        >
          <span className="brand-mark" aria-hidden="true">
            Q
          </span>
          QFA<span className="brand-caption">FOR RUNELITE</span>
        </Link>
        <nav className="site-nav" aria-label="Main navigation">
          {location.pathname === '/' &&
            homeSections.map(([section, label]) => (
              <Link
                key={section}
                to="/"
                hash={section}
                referrerPolicy="no-referrer"
              >
                {label}
              </Link>
            ))}
          {state.user ? (
            <>
              <Link
                to="/history"
                referrerPolicy="no-referrer"
                reloadDocument={crossesAuthorizationBoundary(
                  location.pathname,
                  '/history',
                )}
              >
                Analytics
              </Link>
              <Link
                to="/account"
                referrerPolicy="no-referrer"
                reloadDocument={crossesAuthorizationBoundary(
                  location.pathname,
                  '/account',
                )}
              >
                Account
              </Link>
              <Button variant="secondary" onClick={signOut}>
                Sign out
              </Button>
            </>
          ) : (
            <Link
              to="/login"
              referrerPolicy="no-referrer"
              search={{ return_to: undefined }}
              reloadDocument={crossesAuthorizationBoundary(
                location.pathname,
                '/login',
              )}
            >
              Sign in
            </Link>
          )}
        </nav>
      </header>
      <main id="main" className="site-main" tabIndex={-1}>
        {state.status === 'sign-out-failed' ? (
          <Notice tone="error">
            Your Account view is cleared. The server could not confirm sign-out.
            Try again.{' '}
            <Button variant="secondary" onClick={signOut}>
              Retry sign-out
            </Button>
          </Notice>
        ) : state.status === 'signing-out' || state.status === 'signed-out' ? (
          <Notice>Signing out…</Notice>
        ) : personal && state.status === 'anonymous' ? (
          <Navigate
            reloadDocument={crossesAuthorizationBoundary(
              location.pathname,
              '/login',
            )}
            to="/login"
            search={{ return_to: location.pathname + location.searchStr }}
            replace
          />
        ) : personal && state.status === 'unknown' ? (
          <Notice>Checking your Account…</Notice>
        ) : verified && state.status === 'pending' ? (
          <VerificationRequired
            key={state.generation}
            session={session}
            email={state.user.email}
            onCheck={() => {
              router.invalidate().catch(() => {
                session.retire()
              })
            }}
          />
        ) : (
          <div key={personal ? state.generation : 'public'}>
            <Outlet />
          </div>
        )}
      </main>
      <footer className="site-footer">
        <span>Quality Flipping Algorithm (QFA)</span>
        <span>Manual offers only</span>
        <span>No automated play</span>
        <nav aria-label="Policies" className="flex flex-wrap gap-4 sm:ml-auto">
          <a href="/terms" rel="noreferrer">
            Terms of Service
          </a>
          <a href="/privacy" rel="noreferrer">
            Privacy Notice
          </a>
        </nav>
      </footer>
    </div>
  )
}
