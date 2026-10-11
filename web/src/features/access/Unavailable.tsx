import { Page } from '../../ui/Page'
import { Notice } from '../../ui/Notice'

export function Unavailable({
  title,
  children,
}: {
  title: string
  children?: React.ReactNode
}) {
  return (
    <Page title={title}>
      <div className="placeholder">
        <p>This part of flip is being rebuilt and is not available yet.</p>
        {children}
      </div>
      <p className="page-actions">
        <a href="/" referrerPolicy="no-referrer">
          Home
        </a>
        <a href="/login" referrerPolicy="no-referrer">
          Sign in
        </a>
      </p>
    </Page>
  )
}
export function VerificationRequired() {
  return (
    <Page title="Verify your email">
      <Notice>
        Verify your email address before opening History or connecting RuneLite.
      </Notice>
      <p className="placeholder">
        Email verification and resend pages will return in the next release.
      </p>
      <a href="/account" referrerPolicy="no-referrer">
        Go to Account
      </a>
    </Page>
  )
}
