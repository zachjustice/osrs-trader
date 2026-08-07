import { useMemo, useState } from 'react'
import { fmtDate, fmtGp } from './format'
import { useApiData } from './useApiData'

// Series metadata: key into a /api/timeseries day object, display label, and
// chart color. Kept in one place so the toggle checkboxes, legend, and chart
// lines all stay in sync.
const SERIES = [
  { key: 'flip_profit', label: 'Flip profit', color: '#2e7d32' },
  { key: 'non_flip_income', label: 'Non-flip income', color: '#1565c0' },
  { key: 'non_flip_spend', label: 'Non-flip spend', color: '#c62828' },
]

const WIDTH = 900
const HEIGHT = 320
const PAD_LEFT = 70
const PAD_RIGHT = 20
const PAD_TOP = 20
const PAD_BOTTOM = 40
const PLOT_W = WIDTH - PAD_LEFT - PAD_RIGHT
const PLOT_H = HEIGHT - PAD_TOP - PAD_BOTTOM

// Hand-rolled SVG line chart. No charting library dependency: the data is a
// small number of daily points (a range control caps this at a few hundred
// days in practice), so a from-scratch <svg> keeps the bundle tiny and gives
// full control over the daily/cumulative + toggle interactions. See the
// Phase 4 log entry for the "why no library" note.
function LineChart({ days, visible, mode }) {
  const series = useMemo(() => {
    return SERIES.filter((s) => visible[s.key]).map((s) => {
      let running = 0
      const points = days.map((d) => {
        const raw = d[s.key] ?? 0
        running += raw
        return mode === 'cumulative' ? running : raw
      })
      return { ...s, points }
    })
  }, [days, visible, mode])

  const allValues = series.flatMap((s) => s.points)
  const maxV = allValues.length ? Math.max(0, ...allValues) : 0
  const minV = allValues.length ? Math.min(0, ...allValues) : 0
  const span = maxV - minV || 1

  const xFor = (i) =>
    days.length <= 1
      ? PAD_LEFT + PLOT_W / 2
      : PAD_LEFT + (i / (days.length - 1)) * PLOT_W
  const yFor = (v) => PAD_TOP + PLOT_H - ((v - minV) / span) * PLOT_H

  const zeroY = yFor(0)

  const yTicks = 4
  const tickValues = Array.from({ length: yTicks + 1 }, (_, i) => minV + (span * i) / yTicks)

  // Show at most ~10 x-axis labels regardless of day count, evenly spaced.
  const labelEvery = Math.max(1, Math.ceil(days.length / 10))

  return (
    <svg viewBox={`0 0 ${WIDTH} ${HEIGHT}`} className="graph-svg" role="img">
      {/* gridlines + y-axis labels */}
      {tickValues.map((v, i) => (
        <g key={i}>
          <line
            x1={PAD_LEFT}
            x2={WIDTH - PAD_RIGHT}
            y1={yFor(v)}
            y2={yFor(v)}
            className="grid-line"
          />
          <text x={PAD_LEFT - 8} y={yFor(v) + 4} className="axis-label" textAnchor="end">
            {fmtGp(Math.round(v))}
          </text>
        </g>
      ))}

      {/* zero line, emphasized */}
      <line
        x1={PAD_LEFT}
        x2={WIDTH - PAD_RIGHT}
        y1={zeroY}
        y2={zeroY}
        className="zero-line"
      />

      {/* x-axis labels */}
      {days.map((d, i) =>
        i % labelEvery === 0 ? (
          <text
            key={d.date}
            x={xFor(i)}
            y={HEIGHT - PAD_BOTTOM + 16}
            className="axis-label"
            textAnchor="middle"
          >
            {fmtDate(d.date)}
          </text>
        ) : null
      )}

      {/* series lines */}
      {series.map((s) => (
        <polyline
          key={s.key}
          points={s.points.map((v, i) => `${xFor(i)},${yFor(v)}`).join(' ')}
          fill="none"
          stroke={s.color}
          strokeWidth={2}
        />
      ))}

      {/* series points, with title tooltips */}
      {series.map((s) =>
        s.points.map((v, i) => (
          <circle key={`${s.key}-${i}`} cx={xFor(i)} cy={yFor(v)} r={2.5} fill={s.color}>
            <title>{`${fmtDate(days[i].date)} — ${s.label}: ${fmtGp(v)}`}</title>
          </circle>
        ))
      )}
    </svg>
  )
}

// `range` is `{ start, end }` in epoch SECONDS (or null), owned by App and
// synced to the URL, same shape FlipLog receives -- Graph does not read
// location.search itself.
function timeseriesUrl(range) {
  const params = new URLSearchParams()
  if (range.start !== null) params.set('start', String(range.start))
  if (range.end !== null) params.set('end', String(range.end))
  const qs = params.toString()
  return qs ? `/api/timeseries?${qs}` : '/api/timeseries'
}

function Graph({ refreshToken, range }) {
  const [visible, setVisible] = useState({
    flip_profit: true,
    non_flip_income: true,
    non_flip_spend: true,
  })
  const [mode, setMode] = useState('daily') // 'daily' | 'cumulative'

  const url = timeseriesUrl(range)
  const { data, error, loading } = useApiData(url, [url, refreshToken])

  const toggle = (key) => setVisible((v) => ({ ...v, [key]: !v[key] }))

  if (loading) return <p>Loading…</p>
  if (error) return <div className="error">{error}</div>
  if (!data) return null

  const { days } = data

  if (days.length === 0) {
    return <p>No activity in this range.</p>
  }

  return (
    <div className="graph">
      <div className="graph-controls">
        <div className="graph-legend">
          {SERIES.map((s) => (
            <label key={s.key} className="legend-item">
              <input
                type="checkbox"
                checked={visible[s.key]}
                onChange={() => toggle(s.key)}
              />
              <span className="legend-swatch" style={{ background: s.color }} />
              {s.label}
            </label>
          ))}
        </div>
        <div className="graph-mode">
          <button
            type="button"
            className={mode === 'daily' ? 'preset active' : 'preset'}
            onClick={() => setMode('daily')}
          >
            Daily
          </button>
          <button
            type="button"
            className={mode === 'cumulative' ? 'preset active' : 'preset'}
            onClick={() => setMode('cumulative')}
          >
            Cumulative
          </button>
        </div>
      </div>

      <LineChart days={days} visible={visible} mode={mode} />

      {(data.unrecognized_income > 0 || data.unrecognized_spend > 0) && (
        <p className="muted">
          {data.unrecognized_income > 0 && (
            <>Unrecognized income (all-time; no completion timestamp, so not range-scoped): {fmtGp(data.unrecognized_income)}. </>
          )}
          {data.unrecognized_spend > 0 && (
            <>Unrecognized spend (all-time; no completion timestamp, so not range-scoped): {fmtGp(data.unrecognized_spend)}.</>
          )}
        </p>
      )}
    </div>
  )
}

export default Graph
