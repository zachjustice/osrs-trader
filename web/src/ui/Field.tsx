import { useId } from 'react'
import type { ComponentProps } from 'react'

export function Field({
  label,
  help,
  error,
  ...props
}: Omit<ComponentProps<'input'>, 'id'> & {
  label: string
  help?: string
  error?: string | undefined
}) {
  const id = useId()
  return (
    <div className="field">
      <label htmlFor={id}>{label}</label>
      <input
        {...props}
        id={id}
        aria-invalid={!!error}
        aria-describedby={
          [help ? id + '-help' : '', error ? id + '-error' : '']
            .filter(Boolean)
            .join(' ') || undefined
        }
      />
      {help && (
        <p id={id + '-help'} className="field-help">
          {help}
        </p>
      )}
      {error && (
        <p id={id + '-error'} className="field-error">
          {error}
        </p>
      )}
    </div>
  )
}
