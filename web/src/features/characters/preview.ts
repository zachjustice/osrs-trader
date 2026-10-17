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
export type ConnectionChoice = 'outcome' | 'free_replace'

export function slots(connection: Connection) {
  return `${connection.slots_assigned} of ${connection.slot_capacity} Character ${connection.slot_capacity === 1 ? 'slot is' : 'slots are'} in use`
}

// The choices a pending connection offers: a free replacement only when
// confirming would leave the Character Inactive and another holds the free slot.
export function connectionChoices(connection: Connection): ConnectionChoice[] {
  return connection.outcome === 'inactive' && connection.free_slot_character
    ? ['outcome', 'free_replace']
    : ['outcome']
}

export function connectionEffect(
  connection: Connection,
  choice: ConnectionChoice,
) {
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
