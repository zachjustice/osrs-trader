import { useEffect, useRef } from 'react'

// useErrorFocus returns the ref for a form's ErrorNotice and moves focus to it
// each time the form's state becomes a new error, or any other kind in `kinds`.
export function useErrorFocus(state, kinds = ['error']) {
  const ref = useRef(null)
  const focusable = kinds.includes(state.kind)
  useEffect(() => { if (focusable) ref.current?.focus() }, [state, focusable])
  return ref
}
