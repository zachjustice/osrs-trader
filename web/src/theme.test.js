import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

// The app's colours come only from the theme tokens index.css defines, once
// for the dark palette and again for the light one (display.js picks between
// them). A fixed colour in App.css shows the same in both themes, which is how
// dark-only panels and pale text on a light canvas got in.

const read = name => readFileSync(new URL(name, import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const app = read('./App.css')
const index = read('./index.css')

const fixedColour = /#[0-9a-f]{3,8}\b|\b(?:rgb|hsl)a?\(/i
const tokensUsed = css => new Set([...css.matchAll(/var\((--[\w-]+)\)/g)].map(match => match[1]))
const tokensSet = block => new Map([...block.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)].map(match => [match[1], match[2].trim()]))

function rule(selector) {
  const start = index.indexOf(`${selector} {`)
  expect(start, selector).toBeGreaterThanOrEqual(0)
  return index.slice(start, index.indexOf('}', start))
}

describe('theme tokens', () => {
  it('App.css sets no colour of its own', () => {
    const lines = app.split('\n').filter(line => fixedColour.test(line))
    expect(lines).toEqual([])
  })

  it('every token App.css uses is set by both palettes', () => {
    const dark = tokensSet(rule(':root'))
    const light = tokensSet(rule(":root[data-theme='light']"))
    const used = [...tokensUsed(app)]
    expect(used.filter(token => !dark.has(token))).toEqual([])
    expect(used.filter(token => !light.has(token))).toEqual([])
  })

  it('the system-light palette matches the explicit light one', () => {
    expect(tokensSet(rule(":root:not([data-theme='dark'])"))).toEqual(tokensSet(rule(":root[data-theme='light']")))
  })
})
