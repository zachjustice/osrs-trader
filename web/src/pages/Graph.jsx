import { useMemo, useState } from 'react'
import { gp } from '../format.js'
import { Profit } from './HistoryPanel.jsx'

// Graph is the history page's daily profit and cashflow (issue #189), ported
// from the retired single-user page onto GET /api/timeseries: a hand-rolled
// SVG line chart of the server's local-day buckets -- no charting library
// for a few hundred points -- with each series toggled and a daily or
// cumulative view. The range's totals are printed beside it, so the flip
// profit here can be read against Flip Log and Top Earners.
//
// unrecognized_income and unrecognized_spend are cashflow with no known
// completion time: the server sums them over all history whatever the range
// and never places them in a day, so they are shown apart from the chart and
// never plotted.

const series = [
  { key: 'flip_profit', label: 'Flip profit', className: 'series-profit' },
  { key: 'non_flip_income', label: 'Non-flip income', className: 'series-income' },
  { key: 'non_flip_spend', label: 'Non-flip spend', className: 'series-spend' },
]

const width = 900
const height = 320
const pad = { left: 86, right: 20, top: 20, bottom: 40 }
const plotWidth = width - pad.left - pad.right
const plotHeight = height - pad.top - pad.bottom
const compact = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 })

// dayLabel reads a server day key as that calendar day, never as UTC
// midnight shifted into the browser's zone.
function dayLabel(key) {
  const [year, month, date] = key.split('-').map(Number)
  return new Date(year, month - 1, date).toLocaleDateString(undefined, { month: 'short', day: 'numeric' })
}

function LineChart({ days, visible, mode }) {
  const lines = useMemo(() => series.filter(line => visible[line.key]).map(line => {
    let running = 0
    return { ...line, points: days.map(day => { running += day[line.key]; return mode === 'cumulative' ? running : day[line.key] }) }
  }), [days, visible, mode])

  const values = lines.flatMap(line => line.points)
  const max = Math.max(0, ...values)
  const min = Math.min(0, ...values)
  const span = max - min || 1
  const x = index => days.length <= 1 ? pad.left + plotWidth / 2 : pad.left + (index / (days.length - 1)) * plotWidth
  const y = value => pad.top + plotHeight - ((value - min) / span) * plotHeight
  const ticks = Array.from({ length: 5 }, (_, index) => min + (span * index) / 4)
  const labelEvery = Math.max(1, Math.ceil(days.length / 8))
  const description = `${mode === 'cumulative' ? 'Cumulative' : 'Daily'} ${lines.map(line => line.label.toLowerCase()).join(', ') || 'no series'} from ${dayLabel(days[0].date)} to ${dayLabel(days.at(-1).date)}`

  return <svg viewBox={`0 0 ${width} ${height}`} className="graph-svg" role="img" aria-label={description}>
    {ticks.map(value => <g key={value}>
      <line x1={pad.left} x2={width - pad.right} y1={y(value)} y2={y(value)} className="grid-line" />
      <text x={pad.left - 8} y={y(value) + 4} className="axis-label" textAnchor="end">{compact.format(Math.round(value))}</text>
    </g>)}
    <line x1={pad.left} x2={width - pad.right} y1={y(0)} y2={y(0)} className="zero-line" />
    {days.map((day, index) => index % labelEvery === 0 &&
      <text key={day.date} x={x(index)} y={height - pad.bottom + 20} className="axis-label" textAnchor="middle">{dayLabel(day.date)}</text>)}
    {lines.map(line => <polyline key={line.key} className={`series-line ${line.className}`} fill="none"
      points={line.points.map((value, index) => `${x(index)},${y(value)}`).join(' ')} />)}
    {lines.map(line => line.points.map((value, index) => <circle key={`${line.key}-${days[index].date}`} className={`series-point ${line.className}`} cx={x(index)} cy={y(value)} r={3}>
      <title>{`${dayLabel(days[index].date)} — ${line.label}: ${gp(value)}`}</title>
    </circle>))}
  </svg>
}

function Unrecognized({ data }) {
  return <div className="unrecognized">
    <dl className="history-figures">
      <div><dt>Unrecognized income</dt><dd>{gp(data.unrecognized_income)}</dd></div>
      <div><dt>Unrecognized spend</dt><dd>{gp(data.unrecognized_spend)}</dd></div>
    </dl>
    <p className="refresh-note">No completion time is known for these, so they cover all of your history whatever the range, and are not plotted.</p>
  </div>
}

export default function Graph({ timeseries }) {
  const [visible, setVisible] = useState({ flip_profit: true, non_flip_income: true, non_flip_spend: true })
  const [mode, setMode] = useState('daily')
  const { days } = timeseries
  if (days.length === 0) {
    return <><p className="history-empty">No activity in this range.</p><Unrecognized data={timeseries} /></>
  }
  const total = key => days.reduce((sum, day) => sum + day[key], 0)
  return <>
    <dl className="history-figures graph-totals">
      <div><dt>Flip profit</dt><dd className="graph-flip-total"><Profit value={total('flip_profit')} /></dd></div>
      <div><dt>Non-flip income</dt><dd>{gp(total('non_flip_income'))}</dd></div>
      <div><dt>Non-flip spend</dt><dd>{gp(total('non_flip_spend'))}</dd></div>
    </dl>
    <div className="graph-controls">
      <fieldset className="graph-legend">
        <legend>Series</legend>
        {series.map(line => <label key={line.key} className="legend-item">
          <input type="checkbox" checked={visible[line.key]} onChange={() => setVisible(current => ({ ...current, [line.key]: !current[line.key] }))} />
          <span className={`legend-swatch ${line.className}`} aria-hidden="true" />{line.label}
        </label>)}
      </fieldset>
      <div className="segmented" role="group" aria-label="Graph view">
        {['daily', 'cumulative'].map(value => <button key={value} type="button" aria-pressed={mode === value} onClick={() => setMode(value)}>{value === 'daily' ? 'Daily' : 'Cumulative'}</button>)}
      </div>
    </div>
    <div className="graph-frame"><LineChart days={days} visible={visible} mode={mode} /></div>
    <Unrecognized data={timeseries} />
  </>
}
