export function referrerPolicyFor(path: string) {
  return path === '/authorize' ? 'same-origin' : 'no-referrer'
}

// A document retains its policy across SPA navigation; the native decision
// forms need a new same-origin document before they can send a valid Origin.
export function shellWithPolicy(html: string, policy: string) {
  const meta = '<meta name="referrer" content="no-referrer" />'
  const at = html.indexOf(meta)
  if (
    at < 0 ||
    html.indexOf(meta, at + 1) >= 0 ||
    html.toLowerCase().split('referrer').length !== 3
  )
    throw new Error('The shell must state its referrer policy once.')
  for (const tag of [
    '<script',
    '<link',
    '<style',
    '<img',
    '<iframe',
    '<object',
    '<embed',
    '<base',
  ]) {
    const index = html.toLowerCase().indexOf(tag)
    if (index >= 0 && index < at)
      throw new Error('The referrer policy must precede resources.')
  }
  return html.replace(meta, '<meta name="referrer" content="' + policy + '" />')
}
