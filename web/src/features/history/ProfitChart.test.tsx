import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { expect, it, vi } from 'vitest'
import type { HistorySnapshot } from '../../infrastructure/session'
import type { ChartCursor } from './investigation'
import { ProfitChart } from './ProfitChart'

const snapshot = {
  character_id: 'character-main',
  start_ms: 1_704_067_200_000,
  end_ms: 1_704_412_800_000,
  timezone: 'UTC',
  bucket_interval: 'calendar_day',
  sort: 'completed_at',
  direction: 'desc',
  generated_at_ms: 1_704_412_800_000,
  snapshot_id: 'history-chart-test',
  filters: {
    range: '7d',
    start_date: null,
    end_date: null,
    item_id: null,
    query: null,
  },
  summary: {
    profit: 40,
    flip_count: 4,
    matched_qty: 4,
    buy_cost: 400,
    tax: 16,
    sell_revenue_net: 440,
  },
  completeness: {
    status: 'complete',
    unmatched_buy_count: 0,
    unmatched_sell_count: 0,
    unknown_time_count: 0,
    partial_flip_count: 0,
  },
  items: [],
  buckets: [
    {
      start_ms: 1_704_067_200_000,
      end_ms: 1_704_153_600_000,
      profit: 10,
      cumulative_profit: 10,
    },
    {
      start_ms: 1_704_153_600_000,
      end_ms: 1_704_240_000_000,
      profit: 10,
      cumulative_profit: 20,
    },
    {
      start_ms: 1_704_240_000_000,
      end_ms: 1_704_326_400_000,
      profit: 10,
      cumulative_profit: 30,
    },
    {
      start_ms: 1_704_326_400_000,
      end_ms: 1_704_412_800_000,
      profit: 10,
      cumulative_profit: 40,
    },
  ],
  flips: [],
  next_cursor: null,
} satisfies HistorySnapshot

function Chart({ data = snapshot }: { data?: HistorySnapshot }) {
  const [cursor, setCursor] = useState<ChartCursor>({ kind: 'latest' })
  return <ProfitChart snapshot={data} cursor={cursor} onSelect={setCursor} />
}

const day = 86_400_000
// The same rolling seven days read after midnight: every bucket moves one day
// later and the oldest drops out.
const rolled: HistorySnapshot = {
  ...snapshot,
  start_ms: snapshot.start_ms + day,
  end_ms: snapshot.end_ms + day,
  buckets: [
    ...snapshot.buckets.slice(1),
    {
      start_ms: snapshot.end_ms,
      end_ms: snapshot.end_ms + day,
      profit: 5,
      cumulative_profit: 45,
    },
  ],
}

it('keeps the chosen date when a rolling range shifts past midnight', () => {
  const { rerender } = render(<Chart />)
  const chart = screen.getByRole('slider', { name: 'Cumulative profit' })
  expect(chart.getAttribute('aria-valuenow')).toBe('4')
  fireEvent.keyDown(chart, { key: 'ArrowLeft' })
  fireEvent.keyDown(chart, { key: 'ArrowLeft' })
  expect(chart.getAttribute('aria-valuenow')).toBe('2')
  const chosen = chart.getAttribute('aria-valuetext') ?? ''
  expect(chosen).toMatch(/\+20 gold$/)

  rerender(<Chart data={rolled} />)
  expect(chart.getAttribute('aria-valuenow')).toBe('1')
  expect(chart.getAttribute('aria-valuetext')).toBe(chosen)
  expect(screen.queryByRole('status')).toBeNull()

  fireEvent.keyDown(chart, { key: 'ArrowRight' })
  expect(chart.getAttribute('aria-valuenow')).toBe('2')
})

it('visibly returns to latest when the chosen interval is gone', () => {
  const { rerender } = render(<Chart />)
  const chart = screen.getByRole('slider', { name: 'Cumulative profit' })
  fireEvent.keyDown(chart, { key: 'Home' })
  fireEvent.keyDown(chart, { key: 'ArrowRight' })
  expect(chart.getAttribute('aria-valuenow')).toBe('1')

  rerender(<Chart data={rolled} />)
  expect(chart.getAttribute('aria-valuenow')).toBe('4')
  expect(chart.getAttribute('aria-valuetext')).toMatch(/\+45 gold$/)
  expect(screen.getByRole('status').textContent).toMatch(
    /date you selected is no longer in this chart/,
  )

  fireEvent.keyDown(chart, { key: 'ArrowLeft' })
  expect(chart.getAttribute('aria-valuenow')).toBe('3')
  expect(screen.queryByRole('status')).toBeNull()
})

it('does not remap the chosen day onto a coarser bucket', () => {
  const { rerender } = render(<Chart />)
  const chart = screen.getByRole('slider', { name: 'Cumulative profit' })
  fireEvent.keyDown(chart, { key: 'Home' })
  fireEvent.keyDown(chart, { key: 'ArrowRight' })
  const first = snapshot.buckets[0]
  const last = snapshot.buckets[3]
  if (!first || !last) throw new Error('fixture has four buckets')

  rerender(
    <Chart
      data={{
        ...snapshot,
        bucket_interval: 'calendar_week',
        buckets: [
          {
            start_ms: first.start_ms,
            end_ms: last.end_ms,
            profit: 40,
            cumulative_profit: 40,
          },
        ],
      }}
    />,
  )
  expect(chart.getAttribute('aria-valuenow')).toBe('1')
  expect(screen.getByRole('status').textContent).toMatch(
    /date you selected is no longer in this chart/,
  )
})

it('follows the latest interval until a date is chosen', () => {
  const { rerender } = render(<Chart />)
  const chart = screen.getByRole('slider', { name: 'Cumulative profit' })
  rerender(<Chart data={rolled} />)
  expect(chart.getAttribute('aria-valuetext')).toMatch(/\+45 gold$/)
  expect(screen.queryByRole('status')).toBeNull()
})

it.each([300, 728])(
  'selects plotted endpoints and midpoint from mouse hover at %ipx wide',
  (width) => {
    render(<Chart />)
    const chart = screen.getByRole('slider', { name: 'Cumulative profit' })
    const left = 19
    const viewBoxWidth = 820
    Object.defineProperty(chart, 'viewBox', {
      configurable: true,
      value: { baseVal: { x: 0, y: 0, width: viewBoxWidth, height: 290 } },
    })
    vi.spyOn(chart, 'getBoundingClientRect').mockReturnValue(
      new DOMRect(left, 31, width, (width * 290) / viewBoxWidth),
    )
    const point = (x: number) => left + (x / viewBoxWidth) * width

    fireEvent.pointerMove(chart, { clientX: point(46), pointerType: 'mouse' })
    expect(chart.getAttribute('aria-valuenow')).toBe('0')

    fireEvent.pointerMove(chart, {
      clientX: point(410),
      pointerType: 'mouse',
    })
    expect(chart.getAttribute('aria-valuenow')).toBe('2')

    fireEvent.pointerMove(chart, {
      clientX: point(774),
      pointerType: 'mouse',
    })
    expect(chart.getAttribute('aria-valuenow')).toBe('4')
  },
)
