import { useEffect, useRef } from 'react'

// useErrorFocus returns the ref for a form's ErrorNotice and moves focus to it
// each time the form's state becomes a new error.
export function useErrorFocus(state) {
  const ref = useRef(null)
  useEffect(() => { if (state.kind === 'error') ref.current?.focus() }, [state])
  return ref
}
