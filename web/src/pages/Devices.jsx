import { useState } from 'react'
import { ListState, RevokeControl, Time } from '../access.jsx'
import { revoke, useList } from '../accessList.js'
import { shapes } from '../api.js'
import Link from '../Link.jsx'
import Notice from './Notice.jsx'

// Devices is /account/devices (issue #192): the Account's Linked devices,
// revoked ones included with their history. A device name is untrusted text
// chosen by the Plugin and is only ever rendered as text. Revoking a device
// ends its Plugin sessions, so both lists are loaded again afterwards.

function Fact({ term, children }) {
  return <div className="fact"><dt>{term}</dt><dd>{children}</dd></div>
}

function DeviceRow({ device, activeSessions, onRevoke }) {
  const revoked = device.revoked_at_ms !== null
  return <li className="access-row" data-revoked={revoked}>
    <div className="access-head">
      <h2>{device.name}</h2>
      <span className={revoked ? 'kind-tag revoked-tag' : 'kind-tag'}>{revoked ? 'Revoked' : 'Active'}</span>
    </div>
    <dl className="access-facts">
      <Fact term="Linked"><Time ms={device.created_at_ms} /></Fact>
      <Fact term="Last used"><Time ms={device.last_seen_at_ms} none="Never used" /></Fact>
      <Fact term={revoked ? 'Revoked' : 'Plugin sessions'}>{revoked ? <Time ms={device.revoked_at_ms} /> : `${activeSessions} active`}</Fact>
    </dl>
    {!revoked && <RevokeControl subject={`Linked device ${device.name}`} onConfirm={() => onRevoke(device)}
      consequence="This ends every Plugin session of this device. The device stays listed as revoked." />}
  </li>
}

export default function Devices() {
  const [devices, reloadDevices, retryDevices] = useList('/api/devices', shapes.devices)
  const [sessions, reloadSessions, retrySessions] = useList('/api/sessions', shapes.sessions)
  const [notice, setNotice] = useState(null)

  const onRevoke = async device => {
    setNotice(null)
    const result = await revoke(`/api/devices/${encodeURIComponent(device.id)}`, { done: 'Device revoked.', gone: 'That device is already gone.' })
    setNotice(result.notice)
    if (result.ok) { reloadDevices(); reloadSessions() }
  }
  const state = devices.status === 'ready' && sessions.status !== 'ready' ? sessions : devices
  const retry = () => { retryDevices(); retrySessions() }

  return <>
    <p className="eyebrow">Browser account</p>
    <h1 id="page-title">Linked devices</h1>
    <p className="detail">RuneLite installations linked to this Account. Revoking one ends its access until you link it again. <Link className="text-link" to="/account/sessions">Active sessions</Link></p>
    {notice && <Notice tone={notice.tone}>{notice.text}</Notice>}
    <ListState state={state} retry={retry} noun="devices">{() => devices.body.devices.length === 0
      ? <Notice>No Linked devices.</Notice>
      : <ul className="access-list" aria-label="Linked devices">{devices.body.devices.map(device =>
        <DeviceRow key={device.id} device={device} onRevoke={onRevoke}
          activeSessions={sessions.body.sessions.filter(session => session.device_id === device.id).length} />)}</ul>}
    </ListState>
  </>
}
