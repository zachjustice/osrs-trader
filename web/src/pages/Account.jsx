import Link from '../Link.jsx'
import Notice from './Notice.jsx'

// Account is the overview: who the server says is signed in, and a way into
// each thing that can be changed. A pending Account reaches it too. The
// Linked devices link joins this nav with issue #192's /account/devices page.
export default function Account({ session }) {
  const { user, status } = session
  return <><p className="eyebrow">Browser account</p><h1 id="page-title">Account settings</h1>
    <dl className="account-facts">
      <div><dt>Display name</dt><dd>{user.display_name}</dd></div>
      <div><dt>Email address</dt><dd>{user.email}</dd></div>
      <div><dt>Verification</dt><dd>{status === 'verified' ? 'Verified' : 'Pending verification'}</dd></div>
    </dl>
    {status === 'pending' && <Notice>Open the verification link sent to <strong>{user.email}</strong> to unlock trading.</Notice>}
    <nav className="account-links" aria-label="Manage your Account">
      <Link to="/account/profile">Display name</Link>
      <Link to="/account/password">Password</Link>
      <Link to="/account/email">Email address</Link>
      <Link to="/account/sessions">Sessions</Link>
      <Link to="/settings">Personal preferences</Link>
    </nav>
  </>
}
