import { act, fireEvent, render, screen } from '@testing-library/react'
import { expect, it } from 'vitest'
import { useSubmission } from './submission'

function Sent({ send }: { send: (signal: AbortSignal) => Promise<string> }) {
  const { formRef, pending, failure, submit, outcome } = useSubmission<string>()
  if (outcome !== undefined)
    return <p role="status">{outcome + (pending ? ' (pending)' : '')}</p>
  return (
    <form
      ref={formRef}
      aria-label="Send"
      onSubmit={(event) => {
        event.preventDefault()
        submit(send)
      }}
    >
      {failure && <p role="alert">{failure}</p>}
      <button type="submit">{pending ? 'Sending…' : 'Send'}</button>
    </form>
  )
}

it('settles a submission before its result replaces the form', async () => {
  let signal: AbortSignal | undefined
  render(
    <Sent
      send={(current) => {
        signal = current
        return Promise.resolve('Link sent.')
      }}
    />,
  )
  fireEvent.submit(screen.getByRole('form', { name: 'Send' }))
  expect((await screen.findByRole('status')).textContent).toBe('Link sent.')
  expect(signal?.aborted).toBe(true)
})

it('drops the result of a submission whose form unmounted', async () => {
  let resolve: (value: string) => void = () => {
    throw new Error('Submission did not start')
  }
  let signal: AbortSignal | undefined
  const mounted = render(
    <Sent
      send={(current) => {
        signal = current
        return new Promise((done) => {
          resolve = done
        })
      }}
    />,
  )
  fireEvent.submit(screen.getByRole('form', { name: 'Send' }))
  mounted.unmount()
  expect(signal?.aborted).toBe(true)
  await act(async () => {
    resolve('Link sent.')
    await Promise.resolve()
  })
  expect(screen.queryByRole('status')).toBeNull()
})
