import { act, fireEvent, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it } from 'vitest'
import { OpportunityShowcase } from './OpportunityShowcase'
import { formatGp, opportunities, potentialProfit } from './opportunities'

function clock() {
  return screen.getByTestId('slide-clock')
}
function advance() {
  fireEvent.animationEnd(clock(), { animationName: 'slide-countdown' })
}
function slide() {
  return screen.getByRole('group', { name: /^\d of \d:/ })
}
function emulateReducedMotion() {
  window.matchMedia = (query: string) => ({
    matches: true,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })
}

it('states the offer figures and a plotted latest price that agrees with them', () => {
  render(<OpportunityShowcase />)
  const first = opportunities[0]
  if (!first) throw new Error('missing fixture')
  const view = within(slide())
  expect(view.getByRole('heading', { name: first.name })).toBeTruthy()
  expect(view.getByText(`+${formatGp(potentialProfit(first))}`)).toBeTruthy()
  expect(view.getByText('Potential profit after GE tax')).toBeTruthy()
  expect(view.getByText(formatGp(first.quantity))).toBeTruthy()
  expect(
    view
      .getByRole('slider', { name: 'Hour in price history' })
      .getAttribute('aria-valuetext'),
  ).toBe(`Now: buy ${formatGp(first.buy)} gp, sell ${formatGp(first.sell)} gp`)
  expect(screen.getByText(/Hardcoded example, not a live quote/)).toBeTruthy()
})

it('inspects any hour of the chart by keyboard and exposes every value to assistive technology', async () => {
  const user = userEvent.setup()
  render(<OpportunityShowcase />)
  const first = opportunities[0]
  if (!first) throw new Error('missing fixture')
  const slider = screen.getByRole('slider', { name: 'Hour in price history' })
  await user.tab()
  slider.focus()
  await user.keyboard('{ArrowLeft}')
  expect(slider.getAttribute('aria-valuetext')).toBe(
    `1h ago: buy ${formatGp(first.buyHistory[11] ?? 0)} gp, sell ${formatGp(first.sellHistory[11] ?? 0)} gp`,
  )
  await user.keyboard('{Home}')
  expect(slider.getAttribute('aria-valuenow')).toBe('0')
  await user.keyboard('{ArrowLeft}')
  expect(slider.getAttribute('aria-valuenow')).toBe('0')
  await user.keyboard('{End}{ArrowRight}')
  expect(slider.getAttribute('aria-valuenow')).toBe('12')
  expect(slider.getAttribute('aria-describedby')).toBeTruthy()
  const table = screen.getByRole('table', { name: /mock hourly prices/ })
  expect(within(table).getAllByRole('row')).toHaveLength(14)
})

it('lets visitors choose an item without losing focus, and each item plots its own history', async () => {
  const user = userEvent.setup()
  render(<OpportunityShowcase />)
  const second = opportunities[1]
  if (!second) throw new Error('missing fixture')
  const choice = screen.getByRole('button', { name: second.name })
  await user.click(choice)
  expect(document.activeElement).toBe(choice)
  expect(choice.getAttribute('aria-pressed')).toBe('true')
  expect(
    within(slide()).getByRole('heading', { name: second.name }),
  ).toBeTruthy()
  expect(
    within(slide()).getByRole('slider').getAttribute('aria-valuetext'),
  ).toContain(formatGp(second.buy))
})

it('advances when the seven second clock completes and wraps to the first item', () => {
  render(<OpportunityShowcase />)
  for (const item of opportunities.slice(1)) {
    advance()
    expect(
      within(slide()).getByRole('heading', { name: item.name }),
    ).toBeTruthy()
  }
  advance()
  expect(
    within(slide()).getByRole('heading', {
      name: opportunities[0]?.name ?? '',
    }),
  ).toBeTruthy()
})

it('suspends the clock for pause, mouse hover, focus and a hidden tab, and resumes after each', async () => {
  const user = userEvent.setup()
  render(<OpportunityShowcase />)
  expect(clock().dataset.playing).toBe('true')

  await user.click(
    screen.getByRole('button', { name: 'Pause automatic slides' }),
  )
  expect(clock().dataset.playing).toBe('false')
  const resume = screen.getByRole('button', {
    name: 'Resume automatic slides',
  })
  await user.click(resume)
  act(() => resume.blur())
  await user.unhover(screen.getByRole('article'))
  expect(clock().dataset.playing).toBe('true')

  await user.hover(screen.getByRole('article'))
  expect(clock().dataset.playing).toBe('false')
  await user.unhover(screen.getByRole('article'))
  expect(clock().dataset.playing).toBe('true')

  act(() => screen.getByRole('slider').focus())
  expect(clock().dataset.playing).toBe('false')
  act(() => screen.getByRole('slider').blur())
  expect(clock().dataset.playing).toBe('true')

  const hidden = Object.getOwnPropertyDescriptor(document, 'hidden')
  Object.defineProperty(document, 'hidden', {
    configurable: true,
    get: () => true,
  })
  act(() => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(clock().dataset.playing).toBe('false')
  if (hidden) Object.defineProperty(document, 'hidden', hidden)
  else Reflect.deleteProperty(document, 'hidden')
  act(() => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  expect(clock().dataset.playing).toBe('true')
})

it('keeps the clock when focus moves between controls inside the opportunity', async () => {
  const user = userEvent.setup()
  render(<OpportunityShowcase />)
  const first = screen.getByRole('button', {
    name: opportunities[0]?.name ?? '',
  })
  act(() => first.focus())
  await user.tab()
  expect(clock().dataset.playing).toBe('false')
})

it('does not rotate or animate when reduced motion is requested', () => {
  emulateReducedMotion()
  render(<OpportunityShowcase />)
  expect(screen.queryByTestId('slide-clock')).toBeNull()
  expect(screen.queryByRole('button', { name: /automatic slides/ })).toBeNull()
  expect(screen.getByText('Automatic rotation is off')).toBeTruthy()
  expect(
    screen.getByRole('button', { name: opportunities[2]?.name ?? '' }),
  ).toBeTruthy()
})
