import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useState } from 'react'
import { expect, it, vi } from 'vitest'
import { defaultFilters } from './format'
import { FilterBar } from './FilterBar'

it('keeps a search longer than 100 Unicode code points as a field error', async () => {
  const onFilters = vi.fn()
  function Form() {
    const [search, setSearch] = useState('')
    return (
      <FilterBar
        filters={defaultFilters}
        search={search}
        snapshot={undefined}
        onFilters={onFilters}
        onSearch={setSearch}
        onClear={() => {}}
      />
    )
  }

  const user = userEvent.setup()
  render(<Form />)
  const search = screen.getByRole('searchbox', { name: 'Search your items' })
  await user.type(search, ' ' + '🪙'.repeat(101) + ' ')
  await user.click(screen.getByRole('button', { name: 'Search' }))

  expect(onFilters).not.toHaveBeenCalled()
  expect(search.getAttribute('aria-invalid')).toBe('true')
  expect(search.getAttribute('aria-describedby')).toMatch(/-search-error/)
  expect(
    screen.getByText('Enter 100 or fewer characters for an item name.'),
  ).toBeTruthy()
})
