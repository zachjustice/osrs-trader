import { fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { expect, it, vi } from 'vitest'
import type { HistorySnapshot } from '../../infrastructure/session'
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

function Chart() {
  const [selected, setSelected] = useState<number | null>(null)
  return (
    <ProfitChart
      snapshot={snapshot}
      selected={selected}
      onSelect={setSelected}
    />
  )
}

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
