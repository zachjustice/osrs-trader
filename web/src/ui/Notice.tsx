import type { ReactNode } from 'react'

function focus(node: HTMLDivElement | null) {
  node?.focus()
}
export function Notice({
  children,
  tone = 'info',
  focusOnMount = false,
}: {
  children: ReactNode
  tone?: 'info' | 'success' | 'error'
  focusOnMount?: boolean
}) {
  return (
    <div
      className={'notice notice-' + tone}
      role={tone === 'error' ? 'alert' : 'status'}
      tabIndex={focusOnMount ? -1 : undefined}
      ref={focusOnMount ? focus : undefined}
    >
      {children}
    </div>
  )
}
