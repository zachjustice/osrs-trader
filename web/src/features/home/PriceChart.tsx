import { useId, useRef, useState } from 'react'
import type { PointerEvent } from 'react'
import {
  formatAxisPrice,
  formatGp,
  HISTORY_HOURS,
  hourLabel,
} from './opportunities'
import type { Opportunity } from './opportunities'

const LEFT = 50
const STEP = 25
const TOP = 23
const PLOT_HEIGHT = 130
const BASE = TOP + PLOT_HEIGHT

function at(series: readonly number[], index: number) {
  return series[index] ?? 0
}
function range(series: readonly number[]) {
  return `${formatGp(Math.min(...series))} to ${formatGp(Math.max(...series))} gp`
}

// The range is the chart's semantic control. It remains visually quiet so the
// plotted lines stay readable, while the drawing still accepts direct pointer
// inspection at the plotted coordinate.
export function PriceChart({ item }: { item: Opportunity }) {
  const descriptionId = useId()
  const svg = useRef<SVGSVGElement>(null)
  const [hour, setHour] = useState(HISTORY_HOURS)
  const values = [...item.buyHistory, ...item.sellHistory]
  const padding = (Math.max(...values) - Math.min(...values)) * 0.2
  const low = Math.min(...values) - padding
  const high = Math.max(...values) + padding
  const x = (index: number) => LEFT + index * STEP
  const y = (price: number) =>
    BASE - ((price - low) / (high - low || 1)) * PLOT_HEIGHT
  const points = (series: readonly number[]) =>
    series.map((price, index) => `${x(index)},${y(price)}`).join(' ')
  const clamp = (index: number) => Math.max(0, Math.min(HISTORY_HOURS, index))
  const label = hourLabel(hour)
  const buy = at(item.buyHistory, hour)
  const sell = at(item.sellHistory, hour)

  function inspect(event: PointerEvent<HTMLInputElement>) {
    const transform = svg.current?.getScreenCTM()
    if (!transform) return
    const point = new DOMPoint(event.clientX, event.clientY).matrixTransform(
      transform.inverse(),
    )
    setHour(clamp(Math.round((point.x - LEFT) / STEP)))
  }
  function beginInspection(event: PointerEvent<HTMLInputElement>) {
    // The browser range maps its full transparent hit area. The plotted area
    // can be letterboxed, so this gesture must use the SVG's own transform.
    event.preventDefault()
    event.currentTarget.focus({ preventScroll: true })
    event.currentTarget.setPointerCapture(event.pointerId)
    inspect(event)
  }

  return (
    <div className="price-history">
      <div className="flex items-center justify-between gap-2 mb-4">
        <h3 className="text-sm font-medium m-0">Price history</h3>
        <span className="text-xs tracking-wider text-muted">
          LAST 12 HOURS · MOCK
        </span>
      </div>
      <p className="chart-quotes numeric">
        <span className="text-teal chart-key chart-key-buy">
          Buy <b className="font-medium">{formatGp(buy)}</b>
        </span>
        <span className="text-gold chart-key">
          Sell <b className="font-medium">{formatGp(sell)}</b>
        </span>
        <small className="text-muted">{label} · gp</small>
      </p>
      <p id={descriptionId} className="sr-only">
        {`Mock buy and sell prices for ${item.name} over the last twelve hours, one point each hour. Buy prices ranged from ${range(item.buyHistory)} and sell prices from ${range(item.sellHistory)}. Use the arrow keys, Home and End to inspect each hour.`}
      </p>
      <div className="chart-slider">
        <input
          className="chart-range"
          type="range"
          min="0"
          max={HISTORY_HOURS}
          step="1"
          value={hour}
          aria-label="Hour in price history"
          aria-describedby={descriptionId}
          aria-valuetext={`${label}: buy ${formatGp(buy)} gp, sell ${formatGp(sell)} gp`}
          onChange={(event) => setHour(Number(event.currentTarget.value))}
          onKeyDown={(event) => {
            // Mobile Safari does not consistently take a range to its endpoint
            // for Home and End, even with a hardware keyboard.
            if (event.key === 'Home' || event.key === 'End') {
              event.preventDefault()
              setHour(event.key === 'Home' ? 0 : HISTORY_HOURS)
            }
          }}
          onPointerDown={beginInspection}
          onPointerMove={inspect}
          onPointerUp={inspect}
        />
        <svg
          ref={svg}
          viewBox="0 0 370 187"
          aria-hidden="true"
          focusable="false"
        >
          {[0, 0.5, 1].map((fraction) => {
            const price = low + fraction * (high - low)
            return (
              <g key={fraction}>
                <line
                  x1={LEFT}
                  x2={350}
                  y1={y(price)}
                  y2={y(price)}
                  className="stroke-line"
                  strokeDasharray="3 5"
                  strokeWidth=".7"
                />
                <text
                  x="40"
                  y={y(price) + 4}
                  textAnchor="end"
                  className="fill-muted chart-text"
                >
                  {formatAxisPrice(price)}
                </text>
              </g>
            )
          })}
          <polyline
            points={points(item.sellHistory)}
            className="chart-line stroke-gold"
          />
          <polyline
            points={points(item.buyHistory)}
            className="chart-line stroke-teal"
            strokeDasharray="5 4"
          />
          <line
            x1={x(hour)}
            x2={x(hour)}
            y1="18"
            y2={BASE + 2}
            className="stroke-muted"
            strokeWidth=".8"
            strokeDasharray="2 4"
          />
          <circle
            cx={x(hour)}
            cy={y(sell)}
            r="4"
            className="fill-gold stroke-panel"
            strokeWidth="2"
          />
          <circle
            cx={x(hour)}
            cy={y(buy)}
            r="4"
            className="fill-teal stroke-panel"
            strokeWidth="2"
          />
          {[0, 6, HISTORY_HOURS].map((index) => (
            <text
              key={index}
              x={x(index)}
              y="178"
              textAnchor={
                index === 0
                  ? 'start'
                  : index === HISTORY_HOURS
                    ? 'end'
                    : 'middle'
              }
              className="fill-muted chart-text"
            >
              {hourLabel(index)}
            </text>
          ))}
        </svg>
      </div>
      <table className="sr-only">
        <caption>{`${item.name}: mock hourly prices in gp`}</caption>
        <thead>
          <tr>
            <th scope="col">Time</th>
            <th scope="col">Buy</th>
            <th scope="col">Sell</th>
          </tr>
        </thead>
        <tbody>
          {item.buyHistory.map((price, index) => (
            <tr key={index}>
              <th scope="row">{hourLabel(index)}</th>
              <td>{formatGp(price)}</td>
              <td>{formatGp(at(item.sellHistory, index))}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
