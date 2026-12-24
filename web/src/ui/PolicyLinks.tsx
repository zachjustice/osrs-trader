// Keep in-progress forms and the authorization document open during review.
export function PolicyLinks() {
  return (
    <>
      <a href="/terms" target="_blank" rel="noopener noreferrer">
        Terms of Service
      </a>
      {' and '}
      <a href="/privacy" target="_blank" rel="noopener noreferrer">
        Privacy Notice
      </a>
    </>
  )
}
