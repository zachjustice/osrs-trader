export default function Notice({ children, tone = '' }) {
  return <div className={`notice-box ${tone}`} role="status">{children}</div>
}
