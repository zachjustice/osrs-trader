export default function Notice({ children, tone = '' }) {
  return <div className={`notice-box ${tone}`} role="status">{children}</div>
}

// ErrorNotice is a form's failure message. Its form focuses it (useErrorFocus)
// so a keyboard or screen-reader user lands on what went wrong.
export function ErrorNotice({ children, innerRef }) {
  return <div ref={innerRef} className="notice-box error" role="alert" tabIndex={-1}>{children}</div>
}
