// The pages later issues fill in. Each is reached only once the Account is
// resolved; none reads personal data yet.
const placeholders = {
  '/': ['Verified trading access', 'Trading workspace', 'Research and manual Grand Exchange offer tools will open here.'],
  '/account': ['Browser account', 'Account settings', 'Profile and account controls will open here.'],
  '/account/sessions': ['Browser account', 'Session security', 'Active browser session controls will open here.'],
}

export default function Placeholder({ here }) {
  const [eyebrow, title, detail] = placeholders[here.pathname]
  return <><p className="eyebrow">{eyebrow}</p><h1 id="page-title">{title}</h1><p className="detail">{detail}</p></>
}
