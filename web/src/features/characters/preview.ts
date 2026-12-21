import type { AccountSession } from '../../infrastructure/session'

type Connection = NonNullable<
  Awaited<
    ReturnType<
      NonNullable<
        ReturnType<AccountSession['characterConnectionOptions']>['queryFn']
      >
    >
  >
>

// What confirming does: take the capacity outcome the server previewed, or
// make the explicit free replacement it named a holder for.
export type ConnectionChoice = 'outcome' | 'free_replace' | `paid:${string}`
export function paidChoice(slotID: string): ConnectionChoice {
  return `paid:${slotID}`
}

export function paidSlotName(connection: Connection, slotID: string) {
  const index = connection.slots
    .filter((slot) => slot.kind === 'purchased')
    .findIndex((slot) => slot.slot_id === slotID)
  return `purchased slot ${index + 1}`
}

export function paidSlotChoices(connection: Connection, nowMs: number) {
  return connection.slots.filter(
    (slot) =>
      slot.kind === 'purchased' &&
      slot.last_character_id !== null &&
      (slot.cooldown_ends_at_ms === null || slot.cooldown_ends_at_ms <= nowMs),
  )
}

export function slots(connection: Connection) {
  return `${connection.slots_assigned} of ${connection.slot_capacity} Character ${connection.slot_capacity === 1 ? 'slot is' : 'slots are'} in use`
}

// The choices a pending connection offers: a free replacement only when
// confirming would leave the Character Inactive and another holds the free slot.
export function connectionChoices(
  connection: Connection,
  nowMs: number,
): ConnectionChoice[] {
  const choices: ConnectionChoice[] = ['outcome']
  if (connection.outcome === 'inactive' && connection.free_slot_character)
    choices.push('free_replace')
  for (const slot of paidSlotChoices(connection, nowMs))
    choices.push(paidChoice(slot.slot_id))
  return choices
}

// The replacement the user reviewed, bound to the slot and the Character it
// would displace. A refresh that names another holder invalidates the review.
export type ConnectionSelection =
  | { choice: 'outcome' }
  | { choice: 'invalidated' }
  | { choice: 'free_replace'; holderID: string }
  | { choice: 'paid'; slotID: string; holderID: string | null }

export function selectFreeReplacement(
  connection: Connection,
): ConnectionSelection {
  const holder = connection.free_slot_character
  return holder
    ? { choice: 'free_replace', holderID: holder.character_id }
    : { choice: 'outcome' }
}

export function selectPaidSlot(
  connection: Connection,
  slotID: string,
): ConnectionSelection {
  const slot = connection.slots.find((value) => value.slot_id === slotID)
  return slot
    ? { choice: 'paid', slotID, holderID: slot.character_id }
    : { choice: 'outcome' }
}

// The choice confirming may send: the reviewed one while the connection still
// offers it with the same holder, otherwise the previewed outcome.
export function reviewedChoice(
  connection: Connection,
  selection: ConnectionSelection,
  nowMs: number,
): ConnectionChoice {
  const choices = connectionChoices(connection, nowMs)
  if (selection.choice === 'free_replace')
    return choices.includes('free_replace') &&
      connection.free_slot_character?.character_id === selection.holderID
      ? 'free_replace'
      : 'outcome'
  if (selection.choice === 'paid') {
    const option = paidChoice(selection.slotID)
    const slot = connection.slots.find(
      (value) => value.slot_id === selection.slotID,
    )
    return choices.includes(option) && slot?.character_id === selection.holderID
      ? option
      : 'outcome'
  }
  return 'outcome'
}

export function connectionEffect(
  connection: Connection,
  choice: ConnectionChoice,
  nowMs: number,
) {
  if (choice.startsWith('paid:')) {
    const slot = connection.slots.find(
      (value) => value.slot_id === choice.slice(5),
    )
    if (slot)
      return `It is linked and takes ${paidSlotName(connection, slot.slot_id)}. ${slot.holder_label ? `${slot.holder_label} becomes Inactive and keeps its link and trade history. ` : ''}A 30-day cooldown starts when you confirm and ends about ${new Date(nowMs + connection.reassignment_cooldown_ms).toLocaleString()} if you confirm now.`
  }
  const holder = connection.free_slot_character
  if (choice === 'free_replace' && holder)
    return (
      `It is linked and takes the free Character slot, so it can receive recommendations. ` +
      `${holder.display_label} becomes Inactive and keeps its link and trade history. ` +
      'The free slot has no cooldown, so you can switch back at any time.'
    )
  return connection.outcome === 'assigned'
    ? 'It is linked and takes an open Character slot, so it can receive recommendations.'
    : `It is linked and stays Inactive: ${slots(connection)}. Its trades are still recorded, and it can receive recommendations once it has a slot.`
}

// A confirmed connection records what the confirmation did; its Character
// carries the access it has now, which later assignments and releases change.
// Present-tense guidance follows the current access only.
export function confirmedGuidance(
  access: NonNullable<Connection['character']>['access'],
  connection: Connection,
) {
  const inactive =
    'Its trades are still recorded. Return to RuneLite to see this in the flip panel.'
  switch (access) {
    case 'active':
      return 'It can receive recommendations. Return to RuneLite: the flip panel checks again when its window is active.'
    case 'unassigned':
      return `It is not assigned to a Character slot, so it cannot receive recommendations until you assign one. ${inactive}`
    case 'cooldown':
      return `It is waiting for a purchased Character slot cooldown, so it cannot receive recommendations yet. ${inactive}`
    case 'no_capacity':
      return `${slots(connection)}, so it has no Character slot and cannot receive recommendations yet. ${inactive}`
  }
}
