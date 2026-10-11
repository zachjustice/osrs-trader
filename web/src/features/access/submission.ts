import { useCallback, useRef, useState } from 'react'
import { z } from 'zod'
import { ApiError, safeMessage } from '../../infrastructure/api'

export const emailSchema = z
  .email('Enter a valid email address.')
  .max(254, 'Enter a valid email address.')
// The server counts Unicode characters and keeps every byte, spaces included.
export const newPasswordSchema = z
  .string()
  .refine(
    (value) => [...value].length >= 15,
    'Use at least 15 characters for your password.',
  )
  .refine(
    (value) => [...value].length <= 128,
    'Use at most 128 characters for your password.',
  )
export const passwordRule =
  'Use 15 to 128 characters. Spaces count and are kept exactly as typed.'

export function isUnusableLink(error: unknown) {
  return error instanceof ApiError && error.code === 'invalid_action'
}

// One submission at a time, cancelled when its form unmounts. Failures are
// presented as safe copy; `attempt` remounts the focused error summary so a
// repeated failure is announced again.
export function useSubmission() {
  const [pending, setPending] = useState(false)
  const [failure, setFailure] = useState('')
  const [attempt, setAttempt] = useState(0)
  const submitting = useRef(false)
  const lifetime = useRef<AbortController | null>(null)
  const formRef = useCallback((node: HTMLElement | null) => {
    if (!node) return
    const controller = new AbortController()
    lifetime.current = controller
    return () => {
      controller.abort()
    }
  }, [])
  function fail(message: string) {
    setAttempt((value) => value + 1)
    setFailure(message)
  }
  function submit(
    action: (signal: AbortSignal) => Promise<void>,
    describe: (error: unknown) => string = safeMessage,
  ) {
    const signal = lifetime.current?.signal
    if (submitting.current || !signal || signal.aborted) return
    submitting.current = true
    setPending(true)
    setFailure('')
    const settle = () => {
      submitting.current = false
      if (!signal.aborted) setPending(false)
    }
    action(signal).then(settle, (error: unknown) => {
      settle()
      if (!signal.aborted) fail(describe(error))
    })
  }
  return {
    pending,
    failure,
    attempt,
    formRef,
    submit,
    fail,
    // A client-side validation failure re-announces the field summary.
    invalid: () => fail(''),
  }
}
