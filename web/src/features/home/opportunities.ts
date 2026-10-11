export type Opportunity = {
  id: string
  name: string
  category: string
  image: string
  buy: number
  sell: number
  quantity: number
  hold: string
  // Hourly mock prices from twelve hours ago through now. The last point of
  // each series is the figure shown beside the chart.
  buyHistory: readonly number[]
  sellHistory: readonly number[]
}

export const HISTORY_HOURS = 12

// Hardcoded demonstration data. Nothing here is a market quote.
export const opportunities: readonly Opportunity[] = [
  {
    id: 'super-strength',
    name: 'Super strength(4)',
    category: 'Potion',
    image: '/assets/items/super-strength.png',
    buy: 4210,
    sell: 4490,
    quantity: 100,
    hold: '20–40 min',
    buyHistory: [
      4050, 4080, 4070, 4110, 4160, 4140, 4100, 4120, 4170, 4200, 4180, 4220,
      4210,
    ],
    sellHistory: [
      4330, 4360, 4340, 4390, 4420, 4410, 4370, 4410, 4450, 4480, 4450, 4500,
      4490,
    ],
  },
  {
    id: 'regen-bracelet',
    name: 'Regen bracelet',
    category: 'Equipment',
    image: '/assets/items/regen-bracelet.png',
    buy: 2185000,
    sell: 2260000,
    quantity: 5,
    hold: '1–2 hours',
    buyHistory: [
      2110000, 2125000, 2118000, 2140000, 2160000, 2150000, 2135000, 2155000,
      2175000, 2190000, 2180000, 2195000, 2185000,
    ],
    sellHistory: [
      2190000, 2200000, 2195000, 2215000, 2230000, 2240000, 2225000, 2235000,
      2250000, 2265000, 2255000, 2270000, 2260000,
    ],
  },
  {
    id: 'zulrahs-scales',
    name: "Zulrah's scales",
    category: 'Resource',
    image: '/assets/items/zulrah-scales.png',
    buy: 182,
    sell: 191,
    quantity: 10000,
    hold: '30–60 min',
    buyHistory: [
      190, 189, 191, 188, 187, 188, 186, 184, 185, 183, 181, 183, 182,
    ],
    sellHistory: [
      202, 200, 201, 198, 197, 199, 196, 194, 195, 193, 192, 193, 191,
    ],
  },
  {
    id: 'death-rune',
    name: 'Death rune',
    category: 'Rune',
    image: '/assets/items/death-rune.png',
    buy: 192,
    sell: 201,
    quantity: 10000,
    hold: '30–60 min',
    buyHistory: [
      188, 190, 189, 191, 188, 187, 190, 192, 191, 193, 191, 193, 192,
    ],
    sellHistory: [
      198, 200, 199, 202, 199, 198, 200, 203, 201, 204, 202, 203, 201,
    ],
  },
]

// The Grand Exchange takes 2% of the sale price per item, rounded down, up to
// 5,000,000 gp; sales below 50 gp pay nothing.
const TAX_RATE = 0.02
const TAX_FREE_BELOW = 50
const TAX_CAP = 5_000_000

export function geTax(sellPrice: number) {
  if (sellPrice < TAX_FREE_BELOW) return 0
  return Math.min(Math.floor(sellPrice * TAX_RATE), TAX_CAP)
}

// Assumes the whole quantity buys at the buy price and sells at the sell price.
export function potentialProfit(item: Opportunity) {
  return (item.sell - geTax(item.sell) - item.buy) * item.quantity
}

export function formatGp(value: number) {
  return Math.round(value).toLocaleString('en-US')
}

export function formatAxisPrice(value: number) {
  return value >= 1_000_000
    ? (value / 1_000_000).toFixed(2) + 'm'
    : formatGp(value)
}

export function hourLabel(index: number) {
  return index === HISTORY_HOURS ? 'Now' : HISTORY_HOURS - index + 'h ago'
}
