import Link from '../Link.jsx'
import Notice from './Notice.jsx'
import ResendVerification from './ResendVerification.jsx'

// The app's own views for a page it cannot show yet, or at all.

export function Loading() {
  return <><h1 id="page-title">Loading</h1><Notice>Checking your sign-in…</Notice></>
}

export function SessionError({ error, retry }) {
  return <><h1 id="page-title">Unable to check your sign-in</h1><p className="detail">{error.message}</p><button className="text-button" type="button" onClick={retry}>Try again</button></>
}

export function VerificationRequired({ user }) {
  return <><p className="eyebrow">Verification required</p><h1 id="page-title">Verify your email</h1><p className="detail">Your Account must be verified before this page can open.</p><Notice>Open the verification link sent to <strong>{user.email}</strong>, then sign in again.</Notice><Link className="text-link" to="/verify-email">Enter a verification link</Link><ResendVerification email={user.email} /></>
}

export function NotFound() {
  return <><p className="eyebrow">Not found</p><h1 id="page-title">Page not found</h1><p className="detail">There is no page at this address.</p><Link className="text-link" to="/">Go to the workspace</Link></>
}
