// AccountField is one labelled input whose error is tied to it: the message
// is the input's accessible description, and the input is aria-invalid.
// Password inputs are uncontrolled on purpose -- their value is never held
// in React state -- and the caller clears them through the form.
export function AccountField({ label, name, error, hint, ...input }) {
  const hintId = `${name}-hint`
  const errorId = `${name}-error`
  const describedBy = [hint && hintId, error && errorId].filter(Boolean).join(' ') || undefined
  return <div className="account-field">
    <label htmlFor={name}>{label}</label>
    <input id={name} name={name} aria-invalid={error ? 'true' : undefined} aria-describedby={describedBy} {...input} />
    {hint && <small id={hintId}>{hint}</small>}
    {error && <p id={errorId} className="field-error" role="alert">{error}</p>}
  </div>
}
