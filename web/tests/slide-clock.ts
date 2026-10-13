import type { Page } from '@playwright/test'

// Home's rotation clock is a CSS animation whose end event advances the
// slide, so its computed duration is the rotation cadence and finishing it
// stands in for waiting that cadence out in real time.
const slideClock = (page: Page) => page.getByTestId('slide-clock')

export const clockState = (page: Page) =>
  slideClock(page).evaluate((node) =>
    node.getAnimations().map((animation) => animation.playState),
  )

export const clockTiming = (page: Page) =>
  slideClock(page).evaluate((node) =>
    node.getAnimations().map((animation) => ({
      duration: animation.effect?.getComputedTiming().duration,
      playState: animation.playState,
    })),
  )

export const finishClock = (page: Page) =>
  slideClock(page).evaluate((node) => {
    for (const animation of node.getAnimations()) animation.finish()
  })
