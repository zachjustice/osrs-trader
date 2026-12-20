import { useId } from 'react'
import type { PointerEvent } from 'react'
import type { HistorySnapshot } from '../../infrastructure/session'
import { bucketLabel, intervalName, signed } from './format'
import type { ChartCursor } from './investigation'

const plotLeft = 46
const plotRight = 774

export function ProfitChart({
  snapshot,
  cursor,
  onSelect,
}: {
  snapshot: HistorySnapshot
  cursor: ChartCursor
  onSelect: (cursor: ChartCursor) => void
}) {
  const id = useId()
  const interval = intervalName(snapshot.bucket_interval)
  // The line starts at zero where the selection's first bucket opens.
  const opening = snapshot.buckets[0]?.start_ms ?? snapshot.end_ms
  const points = [
    {
      kind: 'opening' as const,
      label: 'Start of range',
      cumulative: 0,
      startMs: opening,
      endMs: opening,
    },
    ...snapshot.buckets.map((bucket) => ({
      kind: 'interval' as const,
      label: bucketLabel(bucket, snapshot.bucket_interval, snapshot.timezone),
      cumulative: bucket.cumulative_profit,
      startMs: bucket.start_ms,
      endMs: bucket.end_ms,
    })),
  ]
  const chosen =
    cursor.kind === 'opening'
      ? points.findIndex(
          (point) =>
            point.startMs === cursor.startMs && point.endMs === cursor.endMs,
        )
      : cursor.kind === 'interval'
        ? points.findIndex(
            (point) =>
              point.kind === 'interval' &&
              snapshot.bucket_interval === cursor.bucketInterval &&
              point.startMs < cursor.endMs &&
              cursor.startMs < point.endMs,
          )
        : -1
  // A chosen interval this read no longer has falls back to latest, and says so.
  const lost = cursor.kind !== 'latest' && chosen < 0
  const at = chosen < 0 ? points.length - 1 : chosen
  const current = points[at] ?? { label: '', cumulative: 0 }
  const select = (index: number) => {
    const point = points[index]
    if (!point) return
    onSelect(
      point.kind === 'opening'
        ? { kind: 'opening', startMs: point.startMs, endMs: point.endMs }
        : {
            kind: 'interval',
            bucketInterval: snapshot.bucket_interval,
            startMs: point.startMs,
            endMs: point.endMs,
          },
    )
  }
  const values = points.map((point) => point.cumulative)
  const low = Math.min(0, ...values)
  const high = Math.max(1, ...values)
  const spread = Math.max(1, high - low)
  const x = (i: number) =>
    plotLeft + i * ((plotRight - plotLeft) / Math.max(1, points.length - 1))
  const y = (v: number) => 248 - ((v - low) / spread) * 206
  const path = points
    .map((p, i) => `${i ? 'L' : 'M'} ${x(i)} ${y(p.cumulative)}`)
    .join(' ')
  const opened = snapshot.buckets[0]
    ? new Intl.DateTimeFormat(undefined, {
        timeZone: snapshot.timezone,
        dateStyle: 'medium',
        ...(snapshot.bucket_interval === 'hour' ? { timeStyle: 'short' } : {}),
      }).format(snapshot.buckets[0].start_ms)
    : ''
  const selectPointer = (event: PointerEvent<SVGSVGElement>) => {
    const svg = event.currentTarget
    const rectangle = svg.getBoundingClientRect()
    if (!rectangle.width) return
    const viewBox = svg.viewBox.baseVal
    const pointerX =
      viewBox.x +
      ((event.clientX - rectangle.left) / rectangle.width) * viewBox.width
    const horizontal = Math.max(plotLeft, Math.min(plotRight, pointerX))
    select(
      Math.max(
        0,
        Math.min(
          points.length - 1,
          Math.round(
            ((horizontal - plotLeft) / (plotRight - plotLeft)) *
              (points.length - 1),
          ),
        ),
      ),
    )
  }
  return (
    <section className="history-card" aria-labelledby="profit-chart-title">
      <div className="history-card-heading">
        <h2 id="profit-chart-title">
          Cumulative profit{' '}
          <span className="text-muted text-sm">after tax</span>
        </h2>
        <span className="text-muted text-sm">
          Profit · gp · one point per {interval}
        </span>
      </div>
      <div className="history-readout" aria-live="polite">
        <span>{current.label}</span>
        <strong
          className={current.cumulative < 0 ? 'text-danger' : 'text-teal'}
        >
          {signed(current.cumulative)} gp
        </strong>
      </div>
      {lost && (
        <p className="text-muted text-sm" role="status">
          The date you selected is no longer in this chart. Showing the latest.
        </p>
      )}
      <p id={id} className="sr-only">
        Cumulative profit by {interval} starts at zero and ends at{' '}
        {signed(snapshot.summary.profit)} gold after tax. Losses move the line
        down. Use arrow keys to explore values. Home and End select the first
        and last values.
      </p>
      <svg
        className="history-chart"
        viewBox="0 0 820 290"
        role="slider"
        tabIndex={0}
        aria-label="Cumulative profit"
        aria-describedby={id}
        aria-valuemin={0}
        aria-valuemax={points.length - 1}
        aria-valuenow={at}
        aria-valuetext={`${current.label}, ${signed(current.cumulative)} gold`}
        onKeyDown={(event) => {
          const movement =
            event.key === 'ArrowRight' || event.key === 'ArrowUp'
              ? 1
              : event.key === 'ArrowLeft' || event.key === 'ArrowDown'
                ? -1
                : 0
          if (!movement && event.key !== 'Home' && event.key !== 'End') return
          event.preventDefault()
          select(
            event.key === 'Home'
              ? 0
              : event.key === 'End'
                ? points.length - 1
                : Math.max(0, Math.min(points.length - 1, at + movement)),
          )
        }}
        onPointerDown={(event) => {
          if (event.pointerType === 'touch')
            event.currentTarget.setPointerCapture(event.pointerId)
          selectPointer(event)
        }}
        onPointerMove={(event) => {
          if (
            event.pointerType === 'touch' &&
            !event.currentTarget.hasPointerCapture(event.pointerId)
          )
            return
          selectPointer(event)
        }}
      >
        <line
          x1={plotLeft}
          x2={plotRight}
          y1={y(0)}
          y2={y(0)}
          stroke="var(--color-line)"
        />
        <path
          d={path}
          fill="none"
          stroke="var(--color-teal)"
          strokeWidth="3"
          strokeLinejoin="round"
        />
        <line
          x1={x(at)}
          x2={x(at)}
          y1="28"
          y2="255"
          stroke="var(--color-gold)"
          strokeDasharray="4 5"
        />
        <circle
          cx={x(at)}
          cy={y(current.cumulative)}
          r="6"
          fill="var(--color-gold)"
        />
        <text x={plotLeft} y="280" fill="var(--color-muted)" fontSize="14">
          {opened}
        </text>
        <text
          x={plotRight}
          y="280"
          textAnchor="end"
          fill="var(--color-muted)"
          fontSize="14"
        >
          {points[points.length - 1]?.label}
        </text>
      </svg>
      <table className="sr-only">
        <caption>
          Cumulative profit after tax, exact values by {interval}
        </caption>
        <thead>
          <tr>
            <th scope="col">Through</th>
            <th scope="col">Profit</th>
          </tr>
        </thead>
        <tbody>
          {points.map((point, index) => (
            <tr key={index}>
              <th scope="row">{point.label}</th>
              <td>{signed(point.cumulative)} gp</td>
            </tr>
          ))}
        </tbody>
      </table>
    </section>
  )
}
