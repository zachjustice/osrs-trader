// referrerPolicy.js is each page's document referrer policy, the client's
// copy of internal/tradelog/web's handlePageShell. Every page is no-referrer
// except /authorize: its Approve and Deny forms are native posts, which a
// browser sends with "Origin: null" under no-referrer, and the server's CSRF
// check refuses that. same-origin keeps their real Origin and still sends
// nothing to another origin.
//
// A document's policy is fixed by the shell it loaded (the header, and the
// meta tag stated before anything the shell loads), so router.js loads a new
// document whenever a navigation crosses from one policy to the other.

export const shellPolicyMeta = policy => `<meta name="referrer" content="${policy}" />`

export function referrerPolicyFor(pathname) {
  return pathname === '/authorize' ? 'same-origin' : 'no-referrer'
}

// shellWithPolicy is the Vite dev server's version of the server's
// authorizeShell: the shell's one no-referrer statement, ahead of anything it
// loads, rewritten to policy. A shell it cannot rewrite is an error, never
// served with a policy that contradicts the header.
export function shellWithPolicy(html, policy) {
  const meta = shellPolicyMeta('no-referrer')
  const at = html.indexOf(meta)
  const lower = html.toLowerCase()
  if (at < 0 || html.indexOf(meta, at + 1) >= 0 || lower.split('referrer').length !== 3) {
    throw new Error('the shell does not state no-referrer exactly once')
  }
  for (const tag of ['<script', '<link', '<style', '<img', '<iframe', '<object', '<embed', '<base']) {
    const found = lower.indexOf(tag)
    if (found >= 0 && found < at) throw new Error(`the shell's ${tag} precedes its referrer policy`)
  }
  return html.replace(meta, shellPolicyMeta(policy))
}
