---
name: wait-what
description: Rewrite text into ASD-STE100 Simplified Technical English as flat prose — short sentences, active voice, simple words, one idea per sentence. Use when the user asks to rephrase, reword, simplify, "say it plainly / in simple terms / like I'm five", or mentions ASD-STE100, STE, or plain technical English. Applies to plans, docs, changelog and feedback entries, and chat answers.
---

# wait-what — rewrite in Simplified Technical English

Turn dense or technical text into plain, flat prose. Keep the meaning. Keep the
technical names and the numbers. Make the words simple.

## Quick start

Take the source text. Apply the rules below. Return flat prose. Do not add a
review trail. Do not add caveats that the source does not need.

## Rules

- Write one idea in one sentence.
- Keep sentences short. Use about 20 words or fewer for an instruction.
- Use the active voice. Name who does the action.
- Use the present tense.
- Use the imperative for an instruction. For example: "Set the floor."
- Use one word for one meaning. Do not swap in synonyms.
- Use simple words. Replace a hard word with a common word (see the table).
- Use articles: "a", "an", "the".
- Avoid the "-ing" form where a simple verb works. Write "the size step", not
  "sizing".
- Avoid a stack of nouns. Use three nouns together at most.
- Keep the text flat. Use short paragraphs. Do not nest deep lists.
- Keep technical names, code names, and numbers as they are.
- Define each technical term one time, in its own short sentence.
- Add a simple example when a rule or a number is abstract.

## Workflow

1. Read the source. Find the technical terms you must keep.
2. Write a short definition for each term you keep. Use one sentence each.
3. Rewrite the body. Split every long sentence into short ones. Put one idea in
   each sentence. Use the active voice and the present tense.
4. Replace hard words with simple words. Keep one term for one concept.
5. Add a small example where the text is still abstract.
6. Check the result against the rules. Remove any extra words.

## Common word swaps

| Hard word | Simple word |
|---|---|
| utilize / leverage | use |
| in order to | to |
| approximately | about |
| sufficient | enough |
| initiate / commence | start |
| terminate | stop / end |
| modify | change |
| require | need |
| prior to | before |
| subsequent to | after |
| in the event that | if |
| a number of | some / many |
| facilitate | help |

## Example

Before:
"The prefilter currently evaluates each candidate item using only a single
one-hour snapshot, which causes consistently-tradeable items to be intermittently
excluded due to short-term volume noise."

After:
"The prefilter looks at only the last hour of data. One hour is noisy. So a good
item can look bad in one quiet hour, and the prefilter removes it."

## Notes

- If the user names a target format (a plan, a changelog entry, a chat answer),
  keep that format. Change the words, not the structure.
- If the source already reads simply, say so. Do not pad it.
