# Quality Flipping Algorithm (QFA)

**$1 a month or 100 free recommendations a week.** QFA suggests items,
prices and quantities in RuneLite. You place and confirm every offer.

One OSRS Character gets the free allowance. Each suggested buy you place
counts once. Browsing and skipping are free. The first recommendation or
quote request starts a seven-day window. At 100, new buy advice pauses until
reset. Sell guidance continues for those buys.

Use Billing on the website for unlimited recommendations on one Character
at $1 monthly or $10 annually. Paid membership replaces the free slot.
Each additional $1 monthly or $10 annually adds two Characters, up to seven.

## Connect

Plugin Hub submission is pending. For a development build, run
`./gradlew runClient` here with JDK 11. Set **Server address** to
`https://flip.zachjustice.dev` or a trusted development server. Choose
**Connect**, sign in through your browser and approve the device.

The configured server sees your IP address. After authorization it receives
your account hash, character name, membership, world type, gold balance,
GE slots, offers, transactions, item lookups and trading decisions. RuneLite
does not control this server. QFA detects your Character when you log in.
The plugin saves the connection and queues offer evidence locally across
restarts. Log out of the plugin to disconnect. To remove local data, close
all RuneLite windows and remove only `.runelite/plugin-data/flip-copilot`.
This removes saved connections and queued offers for all users of that folder.

## Price history

After you choose an item in a buy or sell offer, the chatbox shows one day
of OSRS Wiki insta-buy and insta-sell averages. It works without a
connection or plan. The Wiki sees your IP address and the item. Set
**Price history** to Off to hide it and stop those requests. Auto gives way
to Flipping Utilities while its offer chart is on.

## Prepare a Plugin Hub submission

Run `./gradlew clean build` and `bash verify-inputs.test.sh`. Check the
listing properties against the descriptor in `QfaPlugin.java`. Test a free
Character before and after the allowance runs out and a paid Character.
Review authorization in `auth/`, reporting in `offers/`, manual suggestions
in `fill/` and access messages in `ui/AccessGuide.java`.

Prepare a plugin-only revision with this directory at the repository root.
Include a maintainer-approved redistribution license before submission.
Use a public HTTPS clone URL ending in `.git` and the full plugin-only commit
in the Hub marker. Include the data disclosure above as the warning.
Confirm the existing marker key `flip-copilot` with reviewers to match the
storage identifier. If a different key is required, plan a separate storage
migration before publication. Request manual review of Filepath.Unchecked
and resolve outstanding findings in the repository's Plugin Hub review.
