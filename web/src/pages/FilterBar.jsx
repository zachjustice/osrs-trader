import { useId, useState } from 'react'
import { rangeProblem } from '../historyFilters.js'

// FilterBar edits the history page's filters (historyFilters.js), ported from
// the retired single-user page. A preset applies at once; a custom range of
// calendar days (in the Account's timezone) and an item name apply on submit,
// so nothing is read
// for a half-typed value. The page mounts it under its filters' value, so
// the drafts here restart from whatever was last applied.

const presetLabels = { all: 'All', '7d': '7 days', '30d': '30 days' }

export default function FilterBar({ filters, setFilters, itemOptions }) {
  const [from, setFrom] = useState(filters.from)
  const [to, setTo] = useState(filters.to)
  const [item, setItem] = useState(filters.item)
  const [problem, setProblem] = useState('')
  const listId = useId()
  const problemId = useId()
  const rangeId = useId()

  function applyRange(event) {
    event.preventDefault()
    const found = from || to ? rangeProblem(from, to) : 'Enter a start date, an end date, or both.'
    setProblem(found)
    if (!found) setFilters({ ...filters, range: 'custom', from, to })
  }

  function applyItem(event) {
    event.preventDefault()
    setFilters({ ...filters, item })
  }

  return <section className="history-filters" aria-label="History filters">
    <div className="filter-group">
      <p className="group-label" id={rangeId}>Range{filters.range === 'custom' && ': custom days'}</p>
      <div className="segmented" role="group" aria-labelledby={rangeId}>
        {Object.keys(presetLabels).map(range => <button key={range} type="button" aria-pressed={filters.range === range}
          onClick={() => { setProblem(''); setFilters({ ...filters, range, from: '', to: '' }) }}>{presetLabels[range]}</button>)}
      </div>
      <form className="filter-form" onSubmit={applyRange} noValidate>
        <label>From<input type="date" value={from} min="1970-01-01" max="9999-12-31" onChange={event => setFrom(event.target.value)} aria-invalid={problem !== ''} aria-describedby={problem ? problemId : undefined} /></label>
        <label>To<input type="date" value={to} min="1970-01-01" max="9999-12-31" onChange={event => setTo(event.target.value)} aria-invalid={problem !== ''} aria-describedby={problem ? problemId : undefined} /></label>
        <button type="submit">Apply range</button>
      </form>
      {problem && <p className="filter-problem" id={problemId} role="alert">{problem}</p>}
    </div>
    <form className="filter-group filter-form" onSubmit={applyItem}>
      <label>Item <small>exact name, Flip Log only</small>
        <input type="text" list={listId} value={item} placeholder="All items" autoComplete="off" onChange={event => setItem(event.target.value)} />
      </label>
      <datalist id={listId}>{itemOptions.map(name => <option key={name} value={name} />)}</datalist>
      <button type="submit">Apply item</button>
      {filters.item && <button type="button" onClick={() => setFilters({ ...filters, item: '' })}>Clear item</button>}
    </form>
  </section>
}
