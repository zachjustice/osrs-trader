import { ESLint } from 'eslint'
import { expect, it } from 'vitest'
import path from 'node:path'

const eslint = new ESLint()
const filename = path.resolve('src/features/sign-in/SignIn.tsx')
const boundary = 'architecture/boundaries'
it.each([
  ["import { useEffect as sync } from 'react'; sync(() => {}, [])", boundary],
  ["export { useEffect as sync } from 'react'", boundary],
  ["export * from 'react'", boundary],
  ["import React from 'react'; React.useEffect(() => {}, [])", boundary],
  [
    "import * as React from 'react'; React['useLayoutEffect'](() => {}, [])",
    boundary,
  ],
  [
    "import React from 'react'; const {useInsertionEffect: sync} = React; sync(() => {})",
    boundary,
  ],
  [
    "import React from 'react'; const R = React; R['use' + 'Effect'](() => {}, [])",
    boundary,
  ],
  [
    "import { default as R } from 'react'; export function Foo() { const effect = 'useEffect'; R[effect](() => {}, []); return null }",
    boundary,
  ],
  [
    "import { HttpClient } from '../../infrastructure/http'; export {HttpClient}",
    boundary,
  ],
  ["import { Shell } from '../../app/Shell'; export {Shell}", boundary],
  [
    "import { Authorize } from '../authorization/Authorize'; export {Authorize}",
    boundary,
  ],
  ["fetch('/api/me')", boundary],
  ["window.fetch('/api/me')", boundary],
  ["const send = fetch; send('/api/me')", boundary],
  [
    "import type {Session} from '../../infrastructure/session'; export type {Session}",
    boundary,
  ],
  [
    "import { createSession } from '../../infrastructure/session.ts'; export const otherSession = createSession()",
    boundary,
  ],
  ["import * as Query from '@tanstack/react-query'; export {Query}", boundary],
  ["export * from '@tanstack/react-query'", boundary],
  ["export { QueryClient as cache } from '@tanstack/react-query'", boundary],
  ["import axios from 'axios'; axios('/api/me')", boundary],
  [
    "const result: any = JSON.parse('{}'); result.user()",
    '@typescript-eslint/no-explicit-any',
  ],
  [
    "const result = JSON.parse('{}'); result.user()",
    '@typescript-eslint/no-unsafe-assignment',
  ],
  [
    "const response = JSON.parse('{}') as {user: string}; export {response}",
    'no-restricted-syntax',
  ],
  ["void Promise.reject('failure')", '@typescript-eslint/no-floating-promises'],
  ["// eslint-disable-next-line\nfetch('/api/me')", boundary],
])(
  'rejects a forbidden agent pattern: %s',
  async (code, rule) => {
    const results = await eslint.lintText(code, { filePath: filename })
    expect(
      results
        .flatMap((result) => result.messages)
        .some((message) => message.ruleId === rule),
    ).toBe(true)
  },
  15_000,
)
it('rejects feature imports from shared UI', async () => {
  const results = await eslint.lintText(
    "import { SignIn } from '../features/sign-in/SignIn'; export {SignIn}",
    { filePath: path.resolve('src/ui/Button.tsx') },
  )
  expect(
    results[0]?.messages.some((message) => message.ruleId === boundary),
  ).toBe(true)
})
it('permits effects only in the explicit adapter and checks their dependency list', async () => {
  const [{ messages } = { messages: [] }] = await eslint.lintFiles([
    'src/infrastructure/BrowserLifecycle.tsx',
  ])
  expect(messages).toEqual([])
})
