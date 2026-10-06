import { useEffect, useLayoutEffect, useRef } from 'react'
import { logout, resolveSession } from './account.js'
import { loadDisplay, useDisplay } from './display.js'
import Link from './Link.jsx'
import Account from './pages/Account.jsx'
import AccountEmail from './pages/AccountEmail.jsx'
import AccountForm from './pages/AccountForm.jsx'
import AccountPassword from './pages/AccountPassword.jsx'
import AccountProfile from './pages/AccountProfile.jsx'
import Authorize from './pages/Authorize.jsx'
import Devices from './pages/Devices.jsx'
import ChangeEmailConfirm from './pages/ChangeEmailConfirm.jsx'
import ForgotPassword from './pages/ForgotPassword.jsx'
import Ledger from './pages/Ledger.jsx'
import Sessions from './pages/Sessions.jsx'
import Reactivate from './pages/Reactivate.jsx'
import ResetPassword from './pages/ResetPassword.jsx'
import Settings from './pages/Settings.jsx'
import { Loading, NotFound, SessionError, VerificationRequired } from './pages/States.jsx'
import VerifyEmail from './pages/VerifyEmail.jsx'
import Workspace from './pages/Workspace.jsx'
import { useLocation } from './router.js'
import { routes } from './routes.js'
import { useSession } from './session.js'
import './App.css'

const pages = {
  '/': Workspace,
  '/account': Account,
  '/account/email': AccountEmail,
  '/account/password': AccountPassword,
  '/account/profile': AccountProfile,
  '/account/sessions': Sessions,
  '/account/devices': Devices,
  '/authorize': Authorize,
  '/change-email/confirm': ChangeEmailConfirm,
  '/history': Ledger,
  '/login': props => <AccountForm {...props} />,
  '/register': props => <AccountForm {...props} register />,
  '/settings': Settings,
  '/verify-email': VerifyEmail,
  '/forgot-password': ForgotPassword,
  '/reset-password': ResetPassword,
  '/reactivate': Reactivate,
}

// Protected renders a page only after GET /api/me has resolved a signed-in
// Account for this very navigation, and mounts it under the Account
// generation, so a new generation drops all of its state at once. A pending
// Account sees a restricted view on a verified page.
function Protected({ here, access, Page }) {
  const session = useSession()
  useEffect(() => { resolveSession(here.key) }, [here.key])
  if (session.checkedKey !== here.key) return <Loading />
  if (session.error) return <SessionError error={session.error} retry={() => resolveSession(here.key, { retry: true })} />
  if (session.status === 'pending' && access === 'verified') return <VerificationRequired user={session.user} />
  return <Page key={`${session.generation}:${here.key}`} here={here} session={session} />
}

function AccountBar({ navigationKey }) {
  const { status, user, checkedKey, error } = useSession()
  if (error || checkedKey !== navigationKey || (status !== 'pending' && status !== 'verified') || !user) return <span className="build-label">Operator console</span>
  return <div className="account-bar">
    <nav className="account-nav" aria-label="Account pages">
      <Link to="/">Workspace</Link><Link to="/history">History</Link><Link to="/settings">Settings</Link><Link to="/account">Account</Link><Link to="/account/sessions">Sessions</Link><Link to="/account/devices">Devices</Link>
    </nav>
    <div className="account-identity" aria-label="Signed in as">
      <strong>{user.display_name}</strong><small>{user.email}</small>
    </div>
    <button className="logout-button" type="button" onClick={logout}>Log out</button>
  </div>
}

// useDisplayPreferences loads the verified Account's display preferences
// once per Account generation and applies its theme to the document; until
// they load, and for anyone else, the theme follows the system (display.js).
function useDisplayPreferences(navigationKey) {
  const { status, generation, checkedKey, error } = useSession()
  const { theme } = useDisplay()
  useEffect(() => {
    if (status === 'verified' && checkedKey === navigationKey && !error) loadDisplay(generation)
  }, [status, generation, checkedKey, navigationKey, error])
  useLayoutEffect(() => {
    if (theme === 'light' || theme === 'dark') document.documentElement.dataset.theme = theme
    else delete document.documentElement.dataset.theme
  }, [theme])
}

export default function App() {
  const here = useLocation()
  useDisplayPreferences(here.key)
  const route = Object.hasOwn(routes, here.pathname) ? routes[here.pathname] : null
  const Page = route && pages[here.pathname]
  const body = useRef(null)
  const first = useRef(here.key)
  useEffect(() => {
    if (here.key === first.current) return
    scrollTo(0, 0)
    body.current?.focus({ preventScroll: true })
  }, [here.key])

  return <main className="shell">
    <header className="masthead">
      <Link className="wordmark" to="/" aria-label="Flip trading workspace"><span className="wordmark-mark" aria-hidden="true"><b>F</b></span><span><strong>flip</strong><small>Grand Exchange research</small></span></Link>
      {route && route.access !== 'public' ? <AccountBar navigationKey={here.key} /> : <span className="build-label">Operator console</span>}
    </header>
    <section ref={body} tabIndex={-1} className={`shell-body ${route?.wide ? 'shell-body-wide' : ''}`} aria-labelledby="page-title">
      {!route ? <NotFound /> : route.access === 'public' ? <Page key={here.key} here={here} /> : <Protected here={here} access={route.access} Page={Page} />}
    </section>
    <footer><span>Manual offers only</span><span aria-hidden="true">•</span><span>No automated play</span></footer>
  </main>
}
