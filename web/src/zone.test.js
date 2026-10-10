import { describe, expect, it } from 'vitest'
import { chosenZone, civilDate, isZone, zoneDayStart } from './zone.js'

const iso = ms => new Date(ms).toISOString()
const hours = (from, to) => (to - from) / 3_600_000

describe('zoneDayStart', () => {
  it('places a day at its zone midnight, whatever the host zone', () => {
    expect(iso(zoneDayStart(2026, 7, 4, 'America/New_York'))).toBe('2026-07-04T04:00:00.000Z')
    expect(iso(zoneDayStart(2026, 7, 4, 'UTC'))).toBe('2026-07-04T00:00:00.000Z')
    expect(iso(zoneDayStart(2026, 7, 4, 'Asia/Tokyo'))).toBe('2026-07-03T15:00:00.000Z')
    expect(iso(zoneDayStart(2026, 7, 4, 'Asia/Kolkata'))).toBe('2026-07-03T18:30:00.000Z')
    expect(iso(zoneDayStart(2026, 7, 4, 'Pacific/Kiritimati'))).toBe('2026-07-03T10:00:00.000Z')
  })

  it('makes a spring-forward day 23 hours and a fall-back day 25', () => {
    const at = (d, m, y) => zoneDayStart(y, m, d, 'America/New_York')
    expect(iso(at(8, 3, 2026))).toBe('2026-03-08T05:00:00.000Z')
    expect(hours(at(8, 3, 2026), at(9, 3, 2026))).toBe(23)
    expect(hours(at(1, 11, 2026), at(2, 11, 2026))).toBe(25)
    // Every later day keeps the new offset: a fixed -04:00 would start Nov 2 an hour early.
    expect(iso(at(2, 11, 2026))).toBe('2026-11-02T05:00:00.000Z')
  })

  it('follows a southern-hemisphere zone through its own changes', () => {
    const at = d => zoneDayStart(2026, 4, d, 'Australia/Sydney')
    expect(iso(at(4))).toBe('2026-04-03T13:00:00.000Z')
    expect(iso(at(5))).toBe('2026-04-04T13:00:00.000Z')
    expect(iso(at(6))).toBe('2026-04-05T14:00:00.000Z')
    expect(hours(at(5), at(6))).toBe(25)
  })

  it('starts a day whose midnight a zone skips at the jump', () => {
    // Havana springs forward at 00:00 on 2026-03-08, so that day opens at 01:00.
    const start = zoneDayStart(2026, 3, 8, 'America/Havana')
    expect(iso(start)).toBe('2026-03-08T05:00:00.000Z')
    expect(civilDate(start, 'America/Havana')).toEqual({ year: 2026, month: 3, day: 8 })
    expect(civilDate(start - 1, 'America/Havana')).toEqual({ year: 2026, month: 3, day: 7 })
  })

  it('handles a zone whose daylight saving change is half an hour', () => {
    // Lord Howe falls back 30 minutes at 02:00 on 2026-04-05, from +11:00 to +10:30.
    expect(iso(zoneDayStart(2026, 4, 5, 'Australia/Lord_Howe'))).toBe('2026-04-04T13:00:00.000Z')
  })

  it('rolls an overflowing day into the next month and year', () => {
    expect(zoneDayStart(2026, 2, 29, 'UTC')).toBe(zoneDayStart(2026, 3, 1, 'UTC'))
    expect(zoneDayStart(2026, 12, 32, 'UTC')).toBe(zoneDayStart(2027, 1, 1, 'UTC'))
    expect(zoneDayStart(2026, 3, 0, 'UTC')).toBe(zoneDayStart(2026, 2, 28, 'UTC'))
  })
})

describe('civilDate', () => {
  it('reads the calendar day an instant falls on in a zone', () => {
    const instant = Date.parse('2026-04-04T13:00:00Z')
    expect(civilDate(instant, 'Australia/Sydney')).toEqual({ year: 2026, month: 4, day: 5 })
    expect(civilDate(instant, 'America/New_York')).toEqual({ year: 2026, month: 4, day: 4 })
    expect(civilDate(instant - 1, 'Australia/Sydney')).toEqual({ year: 2026, month: 4, day: 4 })
  })
})

describe('zone choice', () => {
  it('accepts IANA names and refuses what the server would', () => {
    for (const name of ['America/New_York', 'UTC', 'Asia/Kolkata', 'Etc/GMT+5']) expect(isZone(name), name).toBe(true)
    for (const name of ['', 'Local', 'Mars/Olympus', '+05:00', '-04:00', undefined, null, 5]) expect(isZone(name), String(name)).toBe(false)
  })

  it("uses the Account's zone, else the browser's", () => {
    const browser = Intl.DateTimeFormat().resolvedOptions().timeZone
    expect(chosenZone('Australia/Sydney')).toBe('Australia/Sydney')
    expect(chosenZone(undefined)).toBe(browser)
    expect(chosenZone('Mars/Olympus')).toBe(browser)
    expect(chosenZone('Local')).toBe(browser)
  })
})
