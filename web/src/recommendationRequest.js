// recommendationRequest.js turns the workspace form's text into the body of
// POST /api/recommendations, under the same bounds the server enforces. It
// only checks what the operator typed: it never infers gold from server
// configuration or subtracts commitments; the server's own 422 stays
// authoritative.

export const fieldOrder = ['gold', 'slots', 'activeOffers', 'skip', 'holding', 'horizon']

const maxIds = 1000
const digits = /^\d+$/

export function integer(text) {
  if (!digits.test(text)) return null
  const value = Number(text)
  return Number.isSafeInteger(value) ? value : null
}

export function goldError(text) {
  const normalized = text.trim()
  if (normalized === '') return [null, 'Enter your spendable gold.']
  if (!/^(?:\d+|\d{1,3}(?:,\d{3})+)$/.test(normalized)) return [null, 'Gold must be a whole number of coins, 0 or more.']
  const value = integer(normalized.replaceAll(',', ''))
  if (value === null) return [null, 'Gold must be a whole number of coins, 0 or more.']
  return [value, null]
}

export function slotsError(text) {
  const value = integer(text.trim())
  if (text.trim() === '') return [null, 'Enter how many Grand Exchange Slots are free.']
  if (value === null || value > 8) return [null, 'Free Slots must be a whole number from 0 to 8.']
  return [value, null]
}

function idsError(text) {
  const parts = text.split(/[\s,]+/).filter(Boolean)
  const ids = []
  for (const part of parts) {
    const id = integer(part)
    if (id === null || id === 0) return [null, `“${part}” is not an item id; item ids are positive whole numbers.`]
    if (ids.includes(id)) return [null, `Item id ${id} is listed twice.`]
    ids.push(id)
  }
  if (ids.length > maxIds) return [null, `List at most ${maxIds} item ids.`]
  return [ids, null]
}

// Browser forms ask the operator for the same explicit snapshot the Plugin reads.
export function activeOffersError(text) {
  let offers
  try { offers = JSON.parse(text) } catch { return [null, 'Enter the active Offer snapshot as a JSON array; [] means none.'] }
  if (!Array.isArray(offers) || offers.length > 8) return [null, 'Enter at most eight active Offers.']
  const slots = new Set()
  for (const offer of offers) {
    if (offer === null || typeof offer !== 'object' || Object.keys(offer).sort().join(',') !== 'is_buy,item_id,slot'
      || !Number.isInteger(offer.slot) || offer.slot < 0 || offer.slot > 7 || slots.has(offer.slot)
      || !Number.isSafeInteger(offer.item_id) || offer.item_id < 1 || typeof offer.is_buy !== 'boolean') {
      return [null, 'Each Offer needs a distinct slot (0–7), a positive item_id, and is_buy (true or false).']
    }
    slots.add(offer.slot)
  }
  return [offers, null]
}

export function horizonError(text, available) {
  const value = integer(text)
  if (value === null || !available.includes(value)) return [null, 'Choose one of the Horizons Flip offers.']
  return [value, null]
}

// validate returns { errors } naming each invalid field, or { bodyText }: the
// exact serialized request, which a retry of the same logical request resends
// byte for byte.
export function validate(fields, available) {
  const checks = {
    gold: goldError(fields.gold),
    slots: slotsError(fields.slots),
    activeOffers: activeOffersError(fields.activeOffers),
    skip: idsError(fields.skip),
    holding: idsError(fields.holding),
    horizon: horizonError(fields.horizon, available),
  }
  const errors = {}
  for (const name of fieldOrder) if (checks[name][1]) errors[name] = checks[name][1]
  if (Object.keys(errors).length) return { errors }
  const body = { gold: checks.gold[0], slots: checks.slots[0], active_offers: checks.activeOffers[0] }
  if (checks.skip[0].length) body.skip = checks.skip[0]
  if (checks.holding[0].length) body.holding = checks.holding[0]
  body.horizon_minutes = checks.horizon[0]
  return { bodyText: JSON.stringify(body) }
}
