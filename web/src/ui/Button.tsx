import type { ComponentProps } from 'react'

export function Button({
  variant = 'primary',
  pending = false,
  disabled,
  children,
  ...props
}: ComponentProps<'button'> & {
  variant?: 'primary' | 'secondary'
  pending?: boolean
}) {
  return (
    <button
      type="button"
      {...props}
      className={'button button-' + variant}
      disabled={disabled || pending}
      aria-busy={pending || undefined}
    >
      {children}
    </button>
  )
}
export function ActionLink({ children, ...props }: ComponentProps<'a'>) {
  return (
    <a {...props} className="button button-primary">
      {children}
    </a>
  )
}
