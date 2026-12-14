import { useCallback, useId } from 'react'
import type { ReactNode } from 'react'
import { Button } from './Button'

// Native modal dialogs own focus trapping, Escape and background inertness.
export function Dialog({
  title,
  children,
  onClose,
  pending = false,
  dismissLabel = 'Back to settings',
}: {
  title: string
  children: ReactNode
  onClose: () => void
  pending?: boolean
  dismissLabel?: string
}) {
  const titleId = useId()
  const attach = useCallback((node: HTMLDialogElement | null) => {
    if (!node) return
    const previous = document.activeElement
    node.showModal()
    return () => {
      node.close()
      if (
        previous instanceof HTMLElement &&
        previous !== document.body &&
        previous.isConnected
      ) {
        previous.focus()
        if (document.activeElement === previous) return
      }
      document.querySelector<HTMLElement>('main')?.focus()
    }
  }, [])
  return (
    <dialog
      ref={attach}
      className="dialog"
      aria-labelledby={titleId}
      onCancel={(event) => {
        event.preventDefault()
        if (!pending) onClose()
      }}
    >
      <h2 id={titleId}>{title}</h2>
      {children}
      {pending ? <p role="status">Submitting your change…</p> : null}
      <Button variant="secondary" disabled={pending} onClick={onClose}>
        {dismissLabel}
      </Button>
    </dialog>
  )
}
