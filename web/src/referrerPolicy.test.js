import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { referrerPolicyFor, shellWithPolicy } from './referrerPolicy.js'
import { routes } from './routes.js'

const source = readFileSync(new URL('../index.html', import.meta.url), 'utf8')

describe('referrerPolicyFor', () => {
  it('is same-origin only for /authorize', () => {
    for (const path of Object.keys(routes)) {
      expect(referrerPolicyFor(path), path).toBe(path === '/authorize' ? 'same-origin' : 'no-referrer')
    }
    expect(referrerPolicyFor('/authorize/')).toBe('no-referrer')
    expect(referrerPolicyFor('/unknown')).toBe('no-referrer')
  })
})

describe('shellWithPolicy', () => {
  it('rewrites the source shell, whose policy precedes everything it loads', () => {
    const rewritten = shellWithPolicy(source, 'same-origin')
    expect(rewritten).toContain('<meta name="referrer" content="same-origin" />')
    expect(rewritten).not.toContain('no-referrer')
    expect(shellWithPolicy(source, 'no-referrer')).toBe(source)
  })

  it.each([
    ['missing', '<!doctype html><div id="root"></div>'],
    ['duplicated', '<meta name="referrer" content="no-referrer" /><meta name="referrer" content="no-referrer" />'],
    ['contradicted', '<meta name="referrer" content="no-referrer" /><meta name="REFERRER" content="unsafe-url" />'],
    ['after a script', '<script src="/x.js"></script><meta name="referrer" content="no-referrer" />'],
    ['after a link', '<LINK rel="icon" href="/favicon.svg"><meta name="referrer" content="no-referrer" />'],
  ])('fails closed on a %s policy', (_, html) => {
    expect(() => shellWithPolicy(html, 'same-origin')).toThrow()
  })
})
