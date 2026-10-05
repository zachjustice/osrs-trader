// preferencesForm.js turns the settings form's values into the complete
// PUT /api/preferences document, under the bounds the server enforces
// (internal/preferences.Validate). It only checks what the operator typed;
// the server's own 422 stays authoritative.

import { horizonError, integer } from './recommendationRequest.js'

export const preferencesFieldOrder = ['horizon', 'members', 'blacklist', 'minProfit', 'minMargin', 'theme', 'timezone']

export const themes = ['system', 'light', 'dark']

const maxBlacklistIds = 1000
const maxMinProfitPerSlot = 2147483647
const decimal = /^(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/
const zoneName = /^[A-Z][A-Za-z0-9_+-]*(?:\/[A-Z0-9][A-Za-z0-9_+-]*)*$/

const supportedZones = new Set(typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [])

// timezoneSuggestions are the IANA names this browser lists, for the
// timezone field's suggestions.
export const timezoneSuggestions = ['UTC', ...[...supportedZones].filter(zone => zone !== 'UTC')]

// fieldsFrom is the form's text for a stored preferences document.
export function fieldsFrom(preferences) {
  return {
    horizon: preferences.available_horizons.includes(preferences.default_horizon_minutes) ? String(preferences.default_horizon_minutes) : '',
    members: preferences.members,
    blacklist: preferences.blacklist_ids.join(', '),
    minProfit: String(preferences.min_profit_per_slot),
    minMargin: String(preferences.min_net_margin),
    theme: preferences.display.theme,
    timezone: preferences.display.timezone,
  }
}

function blacklistError(text) {
  const ids = []
  for (const part of text.split(/[\s,]+/).filter(Boolean)) {
    const id = integer(part)
    if (id === null || id === 0) return [null, `“${part}” is not an item id; item ids are positive whole numbers.`]
    if (ids.includes(id)) return [null, `Item id ${id} is listed twice; list each item once.`]
    ids.push(id)
  }
  if (ids.length > maxBlacklistIds) return [null, `List at most ${maxBlacklistIds} item ids.`]
  return [ids, null]
}

function minProfitError(text) {
  const normalized = text.trim()
  if (normalized === '') return [null, 'Enter a minimum profit per Slot, 0 or more.']
  if (!/^(?:\d+|\d{1,3}(?:,\d{3})+)$/.test(normalized)) return [null, 'Minimum profit must be a whole number of coins, 0 or more.']
  const value = integer(normalized.replaceAll(',', ''))
  if (value === null || value > maxMinProfitPerSlot) return [null, `Minimum profit must be at most ${maxMinProfitPerSlot.toLocaleString()} coins.`]
  return [value, null]
}

function minMarginError(text) {
  const normalized = text.trim()
  if (normalized === '') return [null, 'Enter a minimum net margin from 0 to 1.']
  const value = Number(normalized)
  if (!decimal.test(normalized) || !Number.isFinite(value) || value < 0 || value > 1) return [null, 'Minimum net margin must be a number from 0 to 1, such as 0.05 for 5%.']
  return [value, null]
}

function themeError(text) {
  return themes.includes(text) ? [text, null] : [null, 'Choose System, Light or Dark.']
}

// knownTimezone reports whether name is an IANA timezone this browser can
// format with, spelled the way the timezone database spells it. The saved
// value is always kept as it is.
export function knownTimezone(name, saved) {
  if (name === saved) return true
  if (name === 'Local') return false
  let resolved
  try {
    resolved = new Intl.DateTimeFormat('en-US', { timeZone: name }).resolvedOptions().timeZone
  } catch {
    return false
  }
  return supportedZones.has(name) || name === 'UTC' || resolved === name || zoneName.test(name)
}

function timezoneError(text, saved) {
  const name = text.trim()
  if (name === '') return [null, 'Enter a timezone, such as Europe/London or UTC.']
  if (!knownTimezone(name, saved)) return [null, `“${name}” is not a timezone name. Use an IANA name such as Europe/London or UTC.`]
  return [name, null]
}

// validate returns { errors } naming each invalid field, or { document }: the
// complete PUT body against base -- the document the form was loaded from or
// last reconciled with, whose version and notifications it carries unchanged.
export function validate(fields, base) {
  const checks = {
    horizon: horizonError(fields.horizon, base.available_horizons),
    members: [fields.members === true, null],
    blacklist: blacklistError(fields.blacklist),
    minProfit: minProfitError(fields.minProfit),
    minMargin: minMarginError(fields.minMargin),
    theme: themeError(fields.theme),
    timezone: timezoneError(fields.timezone, base.display.timezone),
  }
  const errors = {}
  for (const name of preferencesFieldOrder) if (checks[name][1]) errors[name] = checks[name][1]
  if (Object.keys(errors).length) return { errors }
  return {
    document: {
      default_horizon_minutes: checks.horizon[0],
      members: checks.members[0],
      blacklist_ids: checks.blacklist[0],
      min_profit_per_slot: checks.minProfit[0],
      min_net_margin: checks.minMargin[0],
      display: { theme: checks.theme[0], timezone: checks.timezone[0] },
      notifications: { fills: base.notifications.fills, sound: base.notifications.sound },
      version: base.version,
    },
  }
}

// fieldForDetail names the form field a server 422 detail is about, if any.
export function fieldForDetail(detail) {
  const fields = [
    ['default_horizon_minutes', 'horizon'], ['blacklist_ids', 'blacklist'], ['min_profit_per_slot', 'minProfit'],
    ['min_net_margin', 'minMargin'], ['display.theme', 'theme'], ['display.timezone', 'timezone'],
  ]
  return fields.find(([member]) => detail.includes(member))?.[1] ?? null
}
