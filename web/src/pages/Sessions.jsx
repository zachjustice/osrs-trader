import { useState } from 'react'
import { endCurrentSession } from '../account.js'
import { ListState, RevokeControl, Time } from '../access.jsx'
import { revoke, useList } from '../accessList.js'
import { shapes } from '../api.js'
import Link from '../Link.jsx'
import Notice from './Notice.jsx'

// Sessions is /account/sessions (issue #192): every active Browser session
// and Plugin session of the Account, with confirmed revocation. Revoking this
// browser's own session signs it out exactly as logout does; revoking any
// other only refreshes the list.

const kinds = { browser: 'Browser session', plugin: 'Plugin session' }

function Fact({ term, children }) {
  return <div className="fact"><dt>{term}</dt><dd>{children}</dd></div>
}

function SessionRow({ session, onRevoke }) {
  const subject = `${kinds[session.kind]}${session.kind === 'plugin' ? ` for ${session.label}` : ''} created ${new Date(session.created_at_ms).toLocaleString()}`
  return <li className="access-row" data-kind={session.kind}>
    <div className="access-head">
      <h2>{session.kind === 'plugin' ? session.label : 'Browser'}</h2>
      <span className="kind-tag">{kinds[session.kind]}</span>
      {session.current && <span className="current-tag">This browser</span>}
    </div>
    <dl className="access-facts">
      <Fact term="Created"><Time ms={session.created_at_ms} /></Fact>
      <Fact term="Last seen"><Time ms={session.last_seen_at_ms} none="Not seen yet" /></Fact>
      <Fact term="Expires"><Time ms={session.expires_at_ms} /></Fact>
    </dl>
    <RevokeControl subject={subject} onConfirm={() => onRevoke(session)}
      consequence={session.current ? 'This signs you out of this browser now.' : session.kind === 'plugin' ? 'This ends this Plugin session. Its Linked device stays linked and can sign in again.' : 'This signs that browser out.'} />
  </li>
}

export default function Sessions() {
  const [state, reload, retry] = useList('/api/sessions', shapes.sessions)
  const [notice, setNotice] = useState(null)

  const onRevoke = async session => {
    setNotice(null)
    if (session.current) { await endCurrentSession(session.id); return }
    const result = await revoke(`/api/sessions/${encodeURIComponent(session.id)}`, { done: 'Session revoked.', gone: 'That session is already gone.' })
    setNotice(result.notice)
    if (result.ok) reload()
  }

  return <>
    <p className="eyebrow">Browser account</p>
    <h1 id="page-title">Session security</h1>
    <p className="detail">Browsers and Plugins that can currently act as this Account. Revoke any you do not recognize. <Link className="text-link" to="/account/devices">Linked devices</Link></p>
    {notice && <Notice tone={notice.tone}>{notice.text}</Notice>}
    <ListState state={state} retry={retry} noun="sessions">{({ sessions }) => sessions.length === 0
      ? <Notice>No active sessions.</Notice>
      : <ul className="access-list" aria-label="Active sessions">{sessions.map(session => <SessionRow key={session.id} session={session} onRevoke={onRevoke} />)}</ul>}
    </ListState>
  </>
}
