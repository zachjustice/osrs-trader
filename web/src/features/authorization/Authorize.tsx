import { PolicyLinks } from '../../ui/PolicyLinks'
import { useQuery } from '@tanstack/react-query'
import type { AccountSession } from '../../infrastructure/session'
import { safeMessage } from '../../infrastructure/api'
import { Button } from '../../ui/Button'
import { Notice } from '../../ui/Notice'
import { Page } from '../../ui/Page'

export function Authorize({
  session,
  handle,
}: {
  session: AccountSession
  handle: string | null
}) {
  if (!handle)
    return (
      <Page title="Connection unavailable">
        <Notice>Start a new connection from the RuneLite Plugin.</Notice>
      </Page>
    )
  return <Decision key={handle} session={session} handle={handle} />
}
function Decision({
  session,
  handle,
}: {
  session: AccountSession
  handle: string
}) {
  const query = useQuery(session.authorizationOptions(handle))
  const snapshot = session.getSnapshot()
  if (query.isPending)
    return (
      <Page title="Connect RuneLite">
        <Notice>Loading connection details…</Notice>
      </Page>
    )
  if (!query.data)
    return (
      <Page title="Connection unavailable">
        <Notice tone="error">
          {query.error &&
          'code' in query.error &&
          query.error.code === 'authorization_unavailable'
            ? 'This connection request has expired or was already used. Start again from RuneLite.'
            : safeMessage(query.error)}
        </Notice>
        <Button
          onClick={() => {
            query.refetch().catch(() => {})
          }}
        >
          Try again
        </Button>
      </Page>
    )
  const preview = query.data
  const csrf = session.authorizationToken()
  return (
    <Page title="Connect RuneLite" eyebrow="YOUR LINKED DEVICE">
      {query.isError && (
        <Notice tone="error">
          Connection details could not be refreshed. {safeMessage(query.error)}{' '}
          Last received {new Date(query.dataUpdatedAt).toLocaleTimeString()}.{' '}
          <Button
            variant="secondary"
            onClick={() => {
              query.refetch().catch(() => {})
            }}
          >
            Retry
          </Button>
        </Notice>
      )}
      <p className="page-intro">
        Choose whether to connect this RuneLite installation to your Account.
      </p>
      <dl className="decision-list">
        <div>
          <dt>Account</dt>
          <dd>
            {preview.account.display_name} · {preview.account.email}
          </dd>
        </div>
        <div>
          <dt>Linked device</dt>
          <dd>{preview.device_name}</dd>
        </div>
        <div>
          <dt>Requested access</dt>
          <dd>
            Read recommendations and trade history; upload Offers and record
            Decisions.
          </dd>
        </div>
      </dl>
      <p className="field-help">
        The Plugin can detect Characters automatically and upload queued offers
        after game logout. Review the <PolicyLinks /> before connecting.
      </p>
      <Notice>No access is granted until you approve.</Notice>
      <div className="page-actions">
        {(['approve', 'deny'] as const).map((decision) => (
          <form
            key={decision}
            method="post"
            action={'/api/auth/authorize/' + decision}
          >
            <input type="hidden" name="request_id" value={handle} />
            <input type="hidden" name="review" value={preview.review} />
            <input type="hidden" name="gorilla.csrf.Token" value={csrf ?? ''} />
            <Button
              type="submit"
              variant={decision === 'approve' ? 'primary' : 'secondary'}
              disabled={
                query.isFetching ||
                query.isError ||
                snapshot.status !== 'verified' ||
                !csrf
              }
            >
              {decision === 'approve'
                ? 'Approve connection'
                : 'Deny connection'}
            </Button>
          </form>
        ))}
      </div>
    </Page>
  )
}
