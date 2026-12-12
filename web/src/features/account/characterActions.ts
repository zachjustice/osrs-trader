import type { AccountSession } from '../../infrastructure/session'
import { localTime } from './localTime'

type AccountCharacter = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['charactersOptions']>['queryFn']>
  >
>['characters'][number]
type CharacterSlot = Awaited<
  ReturnType<
    NonNullable<ReturnType<AccountSession['charactersOptions']>['queryFn']>
  >
>['slots'][number]

export type CharacterActionKind =
  'primary' | 'assign' | 'free_replace' | 'reassign' | 'release'

// One choice the Characters area offers for a Character, with the effect it
// previews before anything is sent. A free replacement carries the holder it
// previews, which the request names so a changed slot is refused.
export type CharacterAction = (
  | { kind: Exclude<CharacterActionKind, 'free_replace' | 'reassign'> }
  | { kind: 'free_replace'; replaces: string }
  | { kind: 'reassign'; slot_id: string; replaces?: string }
) & {
  // The button that opens the preview; it names the Character so each row's
  // controls are distinct.
  label: string
  question: string
  effect: string
  submit: string
  // The announcement once the change is committed.
  done: string
}

// The actions available for one Character, derived from the Account's whole
// list so a free replacement can name the Character it would make Inactive.
export function characterActions(
  characters: readonly AccountCharacter[],
  character: AccountCharacter,
  slots: readonly CharacterSlot[] = [],
  cooldownMs = 30 * 24 * 60 * 60 * 1000,
  nowMs = Date.now(),
): CharacterAction[] {
  const name = character.display_label
  const actions: CharacterAction[] = []
  if (character.access === 'active') {
    actions.push({
      kind: 'release',
      label: `Release ${name}`,
      question: `Release ${name}'s Character slot?`,
      effect:
        `${name} becomes Inactive and stops receiving recommendations. Its link and trade history stay, ` +
        `and its ${character.slot_kind ?? 'Character'} slot opens for another Character. ` +
        'Logging in to it in RuneLite will not assign it again.' +
        (character.is_primary ? ` ${name} stays your Primary character.` : ''),
      submit: `Release ${name}`,
      done: `${name} was released and is Inactive.`,
    })
  } else {
    if (
      character.access === 'unassigned' &&
      (slots.length === 0 ||
        slots.some(
          (slot) =>
            slot.character_id === null &&
            (slot.kind === 'free' ||
              slot.last_character_id === null ||
              slot.last_character_id === character.character_id),
        ))
    )
      actions.push({
        kind: 'assign',
        label: `Assign ${name} a slot`,
        question: `Assign ${name} an open Character slot?`,
        effect: `${name} takes an open Character slot and can receive recommendations. Your other Characters keep their slots.`,
        submit: `Assign ${name}`,
        done: `${name} is active.`,
      })
    const holder = characters.find(
      (value) =>
        value.character_id !== character.character_id &&
        value.access === 'active' &&
        value.slot_kind === 'free',
    )
    if (holder)
      actions.push({
        kind: 'free_replace',
        replaces: holder.character_id,
        label: `Replace ${holder.display_label} with ${name}`,
        question: `Replace ${holder.display_label} with ${name} on the free slot?`,
        effect: freeReplacementEffect(name, holder.display_label),
        submit: `Replace ${holder.display_label}`,
        done: `${name} is active on the free slot, and ${holder.display_label} is Inactive.`,
      })
    const purchased = slots.filter((slot) => slot.kind === 'purchased')
    purchased.forEach((slot, index) => {
      if (
        slot.last_character_id === null ||
        slot.last_character_id === character.character_id ||
        (slot.cooldown_ends_at_ms !== null && slot.cooldown_ends_at_ms > nowMs)
      )
        return
      const label = `purchased slot ${index + 1}`
      const replaced = characters.find(
        (value) => value.character_id === slot.character_id,
      )
      const end = localTime(nowMs + cooldownMs)
      actions.push({
        kind: 'reassign',
        slot_id: slot.slot_id,
        ...(slot.character_id ? { replaces: slot.character_id } : {}),
        label: `Reassign ${label} to ${name}`,
        question: `Reassign ${label} to ${name}?`,
        effect: `${name} takes ${label}. ${replaced ? `${replaced.display_label} becomes Inactive. ` : ''}A 30-day cooldown starts when you confirm and ends about ${end} if you confirm now.`,
        submit: `Reassign ${label}`,
        done: `${name} is active on ${label}.`,
      })
    })
  }
  if (!character.is_primary) {
    const primary = characters.find((value) => value.is_primary)
    // Operators read Primary as access; an Inactive Character stays without
    // recommendations in RuneLite until it holds a slot.
    const inactive = character.access !== 'active'
    actions.push({
      kind: 'primary',
      label: `Make ${name} Primary`,
      question: `Make ${name} your Primary character?`,
      effect:
        `${name} becomes your Primary character: the one that keeps free access if paid access ends, ` +
        'and the one Analytics opens on in a new visit.' +
        (primary ? ` ${primary.display_label} stops being Primary.` : '') +
        ' No Character slot changes, and Analytics you already have open keeps the Character it shows.' +
        (inactive
          ? ` ${name} stays Inactive: being Primary does not assign it a Character slot. ` +
            'To receive recommendations, give it a Character slot.'
          : ''),
      submit: `Make ${name} Primary`,
      done: inactive
        ? `${name} is your Primary character and is still Inactive.`
        : `${name} is your Primary character.`,
    })
  }
  return actions
}

function freeReplacementEffect(name: string, holder: string) {
  return (
    `${name} takes the free Character slot and can receive recommendations. ` +
    `${holder} becomes Inactive and keeps its link and trade history. ` +
    'The free slot has no cooldown, so you can switch back at any time.'
  )
}
