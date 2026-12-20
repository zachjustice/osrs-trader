import { expect, it } from 'vitest'
import { geTax, opportunities, potentialProfit } from './opportunities'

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
