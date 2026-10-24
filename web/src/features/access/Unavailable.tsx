import { Page } from '../../ui/Page'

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
      </p>
    </Page>
  )
}

// Reactivation links are retired; the page makes no request and its
// credential was discarded before the router started.
export function Reactivate() {
  return (
    <Page
      title="Reactivation links are no longer used"
      eyebrow="ACCOUNT ACCESS"
    >
      <p className="page-intro">
        flip doesn’t reactivate Accounts from emailed links, so this link can’t
        change anything. If your Account is active, sign in with your email
        address and password. If you’ve forgotten your password, reset it. A
        deactivated Account can’t be reactivated from the website.
      </p>
      <div className="page-actions">
        <a className="button button-primary" href="/login">
          Sign in
        </a>
        <a className="text-action" href="/forgot-password">
          Reset your password
        </a>
      </div>
    </Page>
  )
}

export function NotFound({ signedIn }: { signedIn: boolean }) {
  return (
    <Page title="Page not found" eyebrow="404">
      <p className="page-intro">
        There’s no flip page at this address. Check the link, or continue from
        one of these pages.
      </p>
      <nav aria-label="Suggested pages">
        <ul className="link-list">
          <li>
            <a href="/" referrerPolicy="no-referrer">
              Home
            </a>
            <span>Discover and install the RuneLite Plugin.</span>
          </li>
          {signedIn ? (
            <>
              <li>
                <a href="/history" referrerPolicy="no-referrer">
                  Analytics
                </a>
                <span>Review your completed Flips.</span>
              </li>
              <li>
                <a href="/account" referrerPolicy="no-referrer">
                  Account
                </a>
                <span>Manage your email, password and Linked devices.</span>
              </li>
            </>
          ) : (
            <li>
              <a href="/login" referrerPolicy="no-referrer">
                Sign in
              </a>
              <span>Open Analytics and Account.</span>
            </li>
          )}
        </ul>
      </nav>
    </Page>
  )
}
