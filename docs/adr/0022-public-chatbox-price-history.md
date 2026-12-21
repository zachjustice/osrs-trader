# Keep Chatbox price history independent of Flip access

The RuneLite plugin reads historical averages directly from the OSRS Wiki
so players can see market history even when disconnected or out of free
suggestions. Live quotes and recommendations stay under server access
rules. Direct requests expose the player's IP address and requested item
to the Wiki and carry no Flip credentials or Character data.

## Consequences

Auto displays history on first use without a prompt. This differs from
[RuneLite's example plugin guidance](https://github.com/runelite/example-plugin/blob/master/AGENTS.md#config)
on opt-in for third-party services and may need review for Plugin Hub
distribution.
