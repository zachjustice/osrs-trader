import Link from '../Link.jsx'

// Reactivate is static: it makes no request and accepts no credential.
export default function Reactivate() {
  return <><p className="eyebrow">Account recovery</p><h1 id="page-title">Reactivation is not available yet</h1><p className="detail">Self-service reactivation of a deactivated Account is not yet available.</p><Link className="text-link" to="/login">Back to sign in</Link></>
}
