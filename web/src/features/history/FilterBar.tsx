import { useId } from 'react'
import type {
  HistoryFilters,
  HistorySnapshot,
} from '../../infrastructure/session'
import { Button } from '../../ui/Button'
import {
  customProblem,
  fullDate,
  defaultFilters,
  localDate,
  rangeLabels,
  shiftDate,
} from './format'

type Item = HistorySnapshot['items'][number]
const ranges = ['24h', '7d', '30d', 'all', 'custom'] as const
const suggestionLimit = 8

// FilterBar edits one date and item selection shared by both tabs. Item
// suggestions come only from the caller's own historical items; choosing one
// selects by identity, while submitting text matches names partially.
export function FilterBar({
  filters,
  search,
  snapshot,
  empty = false,
  onFilters,
  onSearch,
  onClear,
}: {
  filters: HistoryFilters
  search: string
  snapshot: HistorySnapshot | undefined
  empty?: boolean
  onFilters: (filters: HistoryFilters, search?: string) => void
  onSearch: (search: string) => void
  onClear: () => void
}) {
  const id = useId()
  const problem = customProblem(filters)
  const term = search.trim()
  const searchProblem =
    Array.from(term).length > 100
      ? 'Enter 100 or fewer characters for an item name.'
      : undefined
  const matches = term
    ? (snapshot?.items ?? []).filter((item) =>
        item.item_name.toLowerCase().includes(term.toLowerCase()),
      )
    : []
  const selectedItem = snapshot?.items.find(
    (item) => item.item_id === filters.itemId,
  )
  const today = snapshot
    ? localDate(snapshot.generated_at_ms, snapshot.timezone)
    : undefined
  const chooseRange = (range: HistoryFilters['range']) => {
    if (range !== 'custom' || filters.startDate) {
      onFilters({ ...filters, range })
      return
    }
    // Custom opens on the dates currently shown, so it starts valid.
    const endDate = snapshot
      ? localDate(snapshot.end_ms - 1, snapshot.timezone)
      : ''
    const startDate =
      snapshot?.start_ms != null
        ? localDate(snapshot.start_ms, snapshot.timezone)
        : endDate && shiftDate(endDate, -6)
    onFilters({ ...filters, range, startDate, endDate })
  }
  const chooseItem = (item: Item) => {
    onFilters({ ...filters, itemId: item.item_id, query: '' }, '')
  }
  const chips = [
    filters.range !== defaultFilters.range && {
      label:
        filters.range === 'custom'
          ? `${filters.startDate || '…'} to ${filters.endDate || '…'}`
          : rangeLabels[filters.range],
      remove: () => {
        onFilters({ ...filters, range: defaultFilters.range })
      },
    },
    filters.itemId !== null && {
      label: `Item: ${selectedItem?.item_name ?? `#${filters.itemId}`}`,
      remove: () => {
        onFilters({ ...filters, itemId: null })
      },
    },
    filters.query.trim() !== '' && {
      label: `Name contains “${filters.query.trim()}”`,
      remove: () => {
        onFilters({ ...filters, query: '' })
      },
    },
  ].filter((chip) => chip !== false)
  return (
    <div className="history-filters">
      <div className="history-filter-row">
        <div className="history-ranges" role="group" aria-label="Date range">
          {ranges.map((range) => (
            <button
              key={range}
              type="button"
              aria-pressed={filters.range === range}
              onClick={() => {
                chooseRange(range)
              }}
            >
              {rangeLabels[range]}
            </button>
          ))}
        </div>
        <form
          role="search"
          aria-label="Your items"
          className="history-search"
          onSubmit={(event) => {
            event.preventDefault()
            if (searchProblem) return
            onFilters({ ...filters, itemId: null, query: term }, '')
          }}
        >
          <label htmlFor={id + '-search'}>Search your items</label>
          <div className="history-search-field">
            <input
              id={id + '-search'}
              type="search"
              value={search}
              autoComplete="off"
              placeholder="Item name"
              aria-invalid={!!searchProblem}
              aria-describedby={
                id +
                '-search-help' +
                (searchProblem ? ' ' + id + '-search-error' : '')
              }
              onChange={(event) => {
                onSearch(event.target.value)
              }}
            />
            <Button type="submit" variant="secondary">
              Search
            </Button>
          </div>
        </form>
      </div>
      <div className="history-suggestions">
        <p id={id + '-search-help'} aria-live="polite">
          {!term
            ? 'Partial names work in any capitalization.'
            : !snapshot && !empty
              ? 'Your items appear once Analytics loads.'
              : matches.length
                ? `${matches.length} of your items ${matches.length === 1 ? 'matches' : 'match'}. Choose one, or search for every name containing “${term}”.`
                : `None of your Flip items contain “${term}”.`}
        </p>
        {searchProblem && (
          <p id={id + '-search-error'} className="field-error">
            {searchProblem}
          </p>
        )}
        {matches.length > 0 && (
          <ul aria-label="Matching items">
            {matches.slice(0, suggestionLimit).map((item) => (
              <li key={item.item_id}>
                <button
                  type="button"
                  onClick={() => {
                    chooseItem(item)
                  }}
                >
                  {item.item_name}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
      {filters.range === 'custom' && (
        <div className="history-custom-dates">
          <label>
            From
            <input
              type="date"
              value={filters.startDate}
              min="1970-01-01"
              max={filters.endDate || today}
              aria-invalid={!!problem}
              aria-describedby={problem ? id + '-dates' : undefined}
              onChange={(event) => {
                onFilters({ ...filters, startDate: event.target.value })
              }}
            />
          </label>
          <label>
            Through
            <input
              type="date"
              value={filters.endDate}
              min={filters.startDate || '1970-01-01'}
              max={today}
              aria-invalid={!!problem}
              aria-describedby={problem ? id + '-dates' : undefined}
              onChange={(event) => {
                onFilters({ ...filters, endDate: event.target.value })
              }}
            />
          </label>
          {problem && (
            <p id={id + '-dates'} className="field-error">
              {problem}
            </p>
          )}
        </div>
      )}
      <div className="history-applied">
        <p className="history-range" aria-live="polite">
          {snapshot ? (
            <>
              {rangeLabels[snapshot.filters.range]}
              {snapshot.start_ms !== null ? (
                <>
                  {' · '}
                  <time dateTime={new Date(snapshot.start_ms).toISOString()}>
                    {fullDate(snapshot.start_ms, snapshot.timezone)}
                  </time>{' '}
                  up to{' '}
                </>
              ) : (
                ' · Every Flip up to '
              )}
              <time dateTime={new Date(snapshot.end_ms).toISOString()}>
                {fullDate(snapshot.end_ms, snapshot.timezone)}
              </time>{' '}
              · <span className="whitespace-nowrap">{snapshot.timezone}</span>
            </>
          ) : problem ? (
            'Choose a valid custom range to see results.'
          ) : empty ? (
            rangeLabels[filters.range]
          ) : (
            'Loading range…'
          )}
        </p>
        {chips.length > 0 && (
          <div className="history-active">
            <span id={id + '-active'}>Active filters</span>
            <ul aria-labelledby={id + '-active'}>
              {chips.map((chip) => (
                <li key={chip.label}>
                  {chip.label}
                  <button
                    type="button"
                    aria-label={'Remove ' + chip.label}
                    onClick={chip.remove}
                  >
                    ×
                  </button>
                </li>
              ))}
            </ul>
            <button type="button" className="history-clear" onClick={onClear}>
              Clear filters
            </button>
          </div>
        )}
      </div>
    </div>
  )
}
