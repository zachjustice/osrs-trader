// quoteRequest.js turns the Quote lookup's text into the path of
// GET /api/quote/{item_id}, under the bounds the server enforces: a positive
// item id, nonnegative safe-integer gold, 0 to 8 Slots and an advertised
// Horizon. The server's own 422 stays authoritative.

import { activeOffersError, goldError, horizonError, integer, slotsError } from './recommendationRequest.js'

export const quoteFieldOrder = ['item', 'gold', 'slots', 'activeOffers', 'horizon']

function itemError(text) {
  const value = integer(text.trim())
  if (text.trim() === '') return [null, 'Enter an item id.']
  if (value === null || value === 0) return [null, 'The item id must be a positive whole number.']
  return [value, null]
}

// validateQuote returns { errors } naming each invalid field, or { path }.
export function validateQuote(fields, available) {
  const checks = {
    item: itemError(fields.item),
    gold: goldError(fields.gold),
    slots: slotsError(fields.slots),
    activeOffers: activeOffersError(fields.activeOffers),
    horizon: horizonError(fields.horizon, available),
  }
  const errors = {}
  for (const name of quoteFieldOrder) if (checks[name][1]) errors[name] = checks[name][1]
  if (Object.keys(errors).length) return { errors }
  const query = new URLSearchParams({ horizon: checks.horizon[0], gold: checks.gold[0], slots: checks.slots[0], active_offers: JSON.stringify(checks.activeOffers[0]) })
  return { path: `/api/quote/${checks.item[0]}?${query}` }
}
