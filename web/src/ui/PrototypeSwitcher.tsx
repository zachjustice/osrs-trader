// THROWAWAY: shared control for the billing variants, excluded in production.
import { useCallback } from 'react'
import type { ReactNode } from 'react'
const variants = ['A', 'B', 'C']
const names: Record<string, string> = {
  A: 'Overview',
  B: 'Settings list',
  C: 'Plan editor',
}
export function PrototypeSwitcher({
  variant,
  onVariant,
  disabled,
  children,
}: {
  variant: string
  onVariant: (next: string) => void
  disabled: boolean
  children: ReactNode
}) {
  const cycle = useCallback(
    (direction: number) => {
      if (!disabled)
        onVariant(
          variants[(variants.indexOf(variant) + direction + 3) % 3] ?? 'A',
        )
    },
    [disabled, onVariant, variant],
  )
  const subscribe = useCallback(
    (node: HTMLDivElement | null) => {
      if (!node) return
      const handle = (event: KeyboardEvent) => {
        if (
          event.target instanceof Element &&
          event.target.closest(
            'input, textarea, select, [contenteditable], dialog',
          )
        )
          return
        if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
          event.preventDefault()
          cycle(event.key === 'ArrowLeft' ? -1 : 1)
        }
      }
      window.addEventListener('keydown', handle)
      return () => window.removeEventListener('keydown', handle)
    },
    [cycle],
  )
  if (import.meta.env.PROD) return null
  return (
    <div className="bp-tools" ref={subscribe} aria-label="Prototype controls">
      <div className="bp-switcher">
        <span className="bp-prototype-label">PROTOTYPE</span>
        <button
          disabled={disabled}
          aria-label="Previous variant"
          onClick={() => cycle(-1)}
        >
          ←
        </button>
        <strong aria-live="polite">
          {variant} · {names[variant]}
        </strong>
        <button
          disabled={disabled}
          aria-label="Next variant"
          onClick={() => cycle(1)}
        >
          →
        </button>
      </div>
      <div className="bp-tools-options">{children}</div>
    </div>
  )
}
