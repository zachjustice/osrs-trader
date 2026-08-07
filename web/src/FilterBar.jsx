import { useEffect, useMemo, useState } from 'react'

// epoch seconds <-> the value shape <input type="datetime-local"> wants
// (local time, no timezone suffix, minute precision).
function secondsToLocalInputValue(sec) {
  if (sec === null || sec === undefined) return ''
  const d = new Date(sec * 1000)
  const pad = (n) => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`
}

function localInputValueToSeconds(value) {
  if (!value) return null
  const ms = new Date(value).getTime()
  if (Number.isNaN(ms)) return null
  return Math.floor(ms / 1000)
}

// Global date-range + item filter bar. `filters` / `onChange` are controlled
// by the parent (App), which owns the URL-synced state. `itemOptions` is the
// list of item names present in the current range, for the searchable select
// (derived from /api/flips' own response -- no new endpoint).
function FilterBar({ filters, onChange, itemOptions }) {
  const [customStart, setCustomStart] = useState(filters.start)
  const [customEnd, setCustomEnd] = useState(filters.end)
  const [itemQuery, setItemQuery] = useState(filters.item)
  const [rangeError, setRangeError] = useState(null)

  // Keep local custom-range inputs in sync if filters change externally
  // (e.g. browser back/forward).
  useEffect(() => {
    setCustomStart(filters.start)
    setCustomEnd(filters.end)
  }, [filters.start, filters.end])

  useEffect(() => {
    setItemQuery(filters.item)
  }, [filters.item])

  const selectPreset = (range) => {
    setRangeError(null)
    onChange({ ...filters, range, start: null, end: null })
  }

  const applyCustomRange = () => {
    // Reject an inverted range (start after end) instead of silently applying
    // it and rendering empty views everywhere.
    if (customStart !== null && customEnd !== null && customStart > customEnd) {
      setRangeError('Start must be on or before end.')
      return
    }
    setRangeError(null)
    onChange({ ...filters, range: 'custom', start: customStart, end: customEnd })
  }

  const applyItem = (value) => {
    setItemQuery(value)
    onChange({ ...filters, item: value })
  }

  const filteredOptions = useMemo(() => {
    if (!itemQuery) return itemOptions.slice(0, 20)
    const needle = itemQuery.toLowerCase()
    return itemOptions.filter((name) => name.toLowerCase().includes(needle)).slice(0, 20)
  }, [itemOptions, itemQuery])

  return (
    <div className="filters">
      <div className="filter-group">
        <span className="filter-label">Range</span>
        <div className="range-presets">
          {['7d', '30d', 'all'].map((r) => (
            <button
              key={r}
              type="button"
              className={filters.range === r ? 'preset active' : 'preset'}
              onClick={() => selectPreset(r)}
            >
              {r === 'all' ? 'All' : r}
            </button>
          ))}
        </div>
        <div className="custom-range">
          <input
            type="datetime-local"
            value={secondsToLocalInputValue(customStart)}
            onChange={(e) => setCustomStart(localInputValueToSeconds(e.target.value))}
          />
          <span className="muted">to</span>
          <input
            type="datetime-local"
            value={secondsToLocalInputValue(customEnd)}
            onChange={(e) => setCustomEnd(localInputValueToSeconds(e.target.value))}
          />
          <button type="button" onClick={applyCustomRange}>
            Apply
          </button>
        </div>
        {rangeError && <span className="range-error">{rangeError}</span>}
      </div>

      <div className="filter-group">
        <span className="filter-label">Item</span>
        <input
          type="text"
          list="item-options"
          placeholder="All items…"
          value={itemQuery}
          onChange={(e) => applyItem(e.target.value)}
        />
        <datalist id="item-options">
          {filteredOptions.map((name) => (
            <option key={name} value={name} />
          ))}
        </datalist>
        {itemQuery && (
          <button type="button" onClick={() => applyItem('')}>
            Clear
          </button>
        )}
      </div>
    </div>
  )
}

export default FilterBar
