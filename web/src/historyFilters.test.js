import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { dayStart, historyPath, interval, rangeProblem } from './historyFilters.js'
import { civilDate } from './zone.js'

const iso = ms => new Date(ms).toISOString()
const ny = 'America/New_York'

describe('dayStart', () => {
  it("is Unix milliseconds at the zone's midnight beginning the day plus offset days", () => {
    expect(iso(dayStart('2026-03-07', ny))).toBe('2026-03-07T05:00:00.000Z')
    expect(iso(dayStart('2026-03-09', ny, 1))).toBe('2026-03-10T04:00:00.000Z')
    expect(iso(dayStart('2026-04-05', 'Australia/Sydney'))).toBe('2026-04-04T13:00:00.000Z')
  })

  it('counts calendar days, not 24-hour spans, across a daylight saving change', () => {
    // 2026-03-08 is 23 hours long in New York and 2026-11-01 is 25.
    expect(dayStart('2026-03-08', ny, 1) - dayStart('2026-03-08', ny)).toBe(23 * 3_600_000)
    expect(dayStart('2026-11-01', ny, 1) - dayStart('2026-11-01', ny)).toBe(25 * 3_600_000)
    expect(iso(dayStart('2026-03-08', ny, 7))).toBe('2026-03-15T04:00:00.000Z')
  })

  it('is the same instant whatever zone the browser itself is in', () => {
    // These are computed from the argument zone alone; the host's zone is not an input.
    expect(dayStart('2026-06-01', 'Asia/Tokyo')).toBe(Date.parse('2026-06-01T00:00:00+09:00'))
    expect(dayStart('2026-06-01', 'America/Los_Angeles')).toBe(Date.parse('2026-06-01T00:00:00-07:00'))
  })

  it('refuses anything that is not a real day from 1970 through 9999', () => {
    for (const value of ['', '2026-3-7', '2026-02-30', '2026-13-01', '1969-12-31', '10000-01-01', 'abc']) {
      expect(dayStart(value, ny), value).toBeNull()
    }
    expect(dayStart('9999-12-31', ny, 1)).toBeGreaterThan(0)
  })

  it('never goes below zero for the first day in a zone ahead of UTC', () => {
    expect(dayStart('1970-01-01', 'Asia/Tokyo')).toBe(0)
    expect(dayStart('1970-01-01', ny)).toBe(5 * 3_600_000)
  })
})

describe('rangeProblem', () => {
  it('judges days by the calendar, in no zone at all', () => {
    expect(rangeProblem('2026-03-07', '2026-03-09')).toBe('')
    expect(rangeProblem('2026-03-09', '2026-03-07')).toBe('The start date must be on or before the end date.')
    expect(rangeProblem('2026-02-30', '')).toBe('Enter a start date from 1970 to 9999.')
    expect(rangeProblem('', '1969-12-31')).toBe('Enter an end date from 1970 to 9999.')
    expect(rangeProblem('1970-01-01', '')).toBe('')
  })
})

describe('interval', () => {
  const now = Date.parse('2026-03-12T16:00:00Z') // 12:00 in New York, 03:00 the 13th in Sydney

  it("resolves a preset to the last N days of the chosen zone, today included", () => {
    expect(iso(interval({ range: '7d' }, now, ny).start_ms)).toBe('2026-03-06T05:00:00.000Z')
    expect(iso(interval({ range: '30d' }, now, ny).start_ms)).toBe('2026-02-11T05:00:00.000Z')
    // The same instant is already the 13th in Sydney, so its week starts on the 7th, at Sydney's midnight.
    expect(iso(interval({ range: '7d' }, now, 'Australia/Sydney').start_ms)).toBe('2026-03-06T13:00:00.000Z')
  })

  it('rolls a preset over at the zone midnight, not the browser or UTC one', () => {
    const before = Date.parse('2026-03-12T03:59:59.999Z') // 23:59:59.999 on the 11th in New York
    const after = Date.parse('2026-03-12T04:00:00Z') // 00:00 on the 12th in New York (EDT)
    // The week's first day is still before the 03-08 change, so its midnight is EST.
    expect(iso(interval({ range: '7d' }, before, ny).start_ms)).toBe('2026-03-05T05:00:00.000Z')
    expect(iso(interval({ range: '7d' }, after, ny).start_ms)).toBe('2026-03-06T05:00:00.000Z')
  })

  it('counts a preset in calendar days across a daylight saving change', () => {
    // On 2026-03-10 (EDT) the week began on 03-04, before the change, so it is at an EST midnight.
    expect(iso(interval({ range: '7d' }, Date.parse('2026-03-10T16:00:00Z'), ny).start_ms)).toBe('2026-03-04T05:00:00.000Z')
    expect(iso(interval({ range: '30d' }, Date.parse('2026-03-10T16:00:00Z'), ny).start_ms)).toBe('2026-02-09T05:00:00.000Z')
  })

  it("resolves a custom range's days to the zone's half-open interval", () => {
    const filters = { range: 'custom', from: '2026-03-07', to: '2026-03-09' }
    expect(interval(filters, now, ny)).toEqual({ start_ms: Date.parse('2026-03-07T00:00:00-05:00'), end_ms: Date.parse('2026-03-10T00:00:00-04:00') })
    expect(interval({ ...filters, to: '' }, now, ny)).toEqual({ start_ms: Date.parse('2026-03-07T00:00:00-05:00') })
    expect(interval({ ...filters, from: '' }, now, 'Asia/Tokyo')).toEqual({ end_ms: Date.parse('2026-03-10T00:00:00+09:00') })
  })

  it('bounds nothing for all', () => {
    expect(interval({ range: 'all' }, now, ny)).toEqual({})
  })
})

describe('historyPath', () => {
  it('writes the interval, the item for the Flip Log, and the zone for the graph', () => {
    expect(historyPath('/api/top-items', {})).toBe('/api/top-items')
    expect(historyPath('/api/flips', { start_ms: 5, end_ms: 9 }, { item: 'Fire rune' })).toBe('/api/flips?item=Fire+rune&start_ms=5&end_ms=9')
    expect(historyPath('/api/timeseries', {}, { tz: 'Australia/Sydney' })).toBe('/api/timeseries?tz=Australia%2FSydney')
    expect(historyPath('/api/timeseries', { start_ms: 5 }, { tz: ny })).toBe('/api/timeseries?start_ms=5&tz=America%2FNew_York')
  })
})

// matching_scenarios.json is the Go side's frozen day bucketing. Every
// scenario names the zone its days are read in; the client must place the
// same days on the same instants, including across daylight saving changes
// (Sydney's extra hour and Havana's skipped midnight).
describe('the matching scenarios', () => {
  const scenarios = JSON.parse(readFileSync(new URL('../../internal/tradelog/matching/testdata/matching_scenarios.json', import.meta.url), 'utf8'))
  const pad = n => String(n).padStart(2, '0')
  const dateOf = (ms, zone) => { const { year, month, day } = civilDate(ms, zone); return `${year}-${pad(month)}-${pad(day)}` }

  it('includes a zone different from New York', () => {
    expect(scenarios.some(scenario => scenario.ts_tz === 'Australia/Sydney')).toBe(true)
  })

  it("puts every realized lot on the day the server's series gives it", () => {
    for (const scenario of scenarios) {
      const { ts_start_ms: start, ts_end_ms: end, ts_tz: zone } = scenario
      expect(zone, scenario.name).toBeTruthy()
      const profitByDay = {}
      for (const lot of scenario.result.lots) {
        const sold = lot.sell_completed_at_ms
        if ((start !== null && sold < start) || (end !== null && sold >= end)) continue
        const date = dateOf(sold, zone)
        profitByDay[date] = (profitByDay[date] ?? 0) + lot.profit
      }
      for (const day of scenario.timeseries.days) {
        expect(day.flip_profit, `${scenario.name} ${day.date}`).toBe(profitByDay[day.date] ?? 0)
        delete profitByDay[day.date]
      }
      expect(profitByDay, scenario.name).toEqual({})
    }
  })

  it('resolves each daylight saving range from its calendar days to the scenario instants', () => {
    const zoned = scenarios.filter(scenario => scenario.ts_tz !== 'America/New_York')
    expect(zoned.map(scenario => scenario.ts_tz)).toEqual(expect.arrayContaining(['Australia/Sydney', 'America/Havana']))
    for (const scenario of zoned) {
      const days = scenario.timeseries.days.map(day => day.date)
      // The server's first and last days are the range's calendar days; the exclusive end is the midnight after the last.
      expect(dayStart(days[0], scenario.ts_tz), scenario.name).toBe(scenario.ts_start_ms)
      expect(dayStart(days.at(-1), scenario.ts_tz, 1), scenario.name).toBe(scenario.ts_end_ms)
    }
  })
})
