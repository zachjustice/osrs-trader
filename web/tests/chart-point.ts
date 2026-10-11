import type { Page } from '@playwright/test'

export async function plottedPoint(page: Page, x: number, y: number) {
  return page.locator('.chart-slider svg').evaluate(
    (svg, point) => {
      if (!(svg instanceof SVGSVGElement))
        throw new Error('chart is not an SVG element')
      const transform = svg.getScreenCTM()
      if (!transform) throw new Error('chart has no screen transform')
      const at = new DOMPoint(point.x, point.y).matrixTransform(transform)
      return { x: at.x, y: at.y }
    },
    { x, y },
  )
}
