import { expect, it } from 'vitest'
import {
  geTax,
  HISTORY_HOURS,
  hourLabel,
  opportunities,
  potentialProfit,
} from './opportunities'

it('taxes each item at 2% rounded down, caps it and exempts sales below 50 gp', () => {
  expect(geTax(49)).toBe(0)
  expect(geTax(50)).toBe(1)
  expect(geTax(199)).toBe(3)
  expect(geTax(2_260_000)).toBe(45_200)
  expect(geTax(900_000_000)).toBe(5_000_000)
})

it('computes profit from per-item tax so a lot never rounds in the visitor’s favour', () => {
  const [strength, , scales] = opportunities
  expect(strength && potentialProfit(strength)).toBe((4490 - 89 - 4210) * 100)
  expect(scales && potentialProfit(scales)).toBe((191 - 3 - 182) * 10000)
})

it('plots thirteen hourly points per item whose latest values are the offer prices', () => {
  for (const item of opportunities) {
    expect(item.buyHistory).toHaveLength(HISTORY_HOURS + 1)
    expect(item.sellHistory).toHaveLength(HISTORY_HOURS + 1)
    expect(item.buyHistory.at(-1)).toBe(item.buy)
    expect(item.sellHistory.at(-1)).toBe(item.sell)
    expect(potentialProfit(item)).toBeGreaterThan(0)
  }
})

it('gives every item its own history', () => {
  const histories = opportunities.map((item) =>
    JSON.stringify([item.buyHistory, item.sellHistory]),
  )
  expect(new Set(histories).size).toBe(opportunities.length)
})

it('labels the oldest point twelve hours ago and the newest now', () => {
  expect(hourLabel(0)).toBe('12h ago')
  expect(hourLabel(11)).toBe('1h ago')
  expect(hourLabel(HISTORY_HOURS)).toBe('Now')
})
