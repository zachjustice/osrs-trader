package web

import "errors"

// ErrAuthenticationRequired is why `flip web` does not start.
//
// Every route this package serves is personal. The offer ledger, the
// decisions, the overrides, the realized flips, the daily cashflow and the
// live budget that sizes /api/recommendations are all one Account's
// Portfolio, and journal.db is now shared between Accounts. Serving any of
// them needs a caller this process has authenticated and can scope the
// request to, and this build has none: browser login and the protected
// personal APIs are the next feature (see the step-03 authentication work),
// not this one.
//
// So the refusal is total, and it is deliberately not one flag away from
// being lifted. An owner named by a query parameter, a request body, a
// header or a config key would let whatever can reach the bind address read
// and write that Account's trading record -- while LOOKING like
// authorization, because the schema already carries owners. Schema ownership
// says whose row this is; it never says who is allowed to ask.
//
// It is a constant error rather than a check against the journal file
// because the missing piece is the authentication boundary, not a property
// of anybody's database: there is no journal.db, freshly created or fully
// converted, that this build could safely expose. Keeping it a value also
// keeps the refusal ahead of every side effect -- `flip web` returns it
// before opening a journal, importing the plugin's Offer History File,
// starting the scheduler that journals scored runs, or binding a port.
var ErrAuthenticationRequired = errors.New(
	"`flip web` cannot start: this build has no browser authentication, and every route it serves " +
		"is personal -- the offer ledger, decisions, overrides, realized flips, and the live budget " +
		"behind the plugin's recommendations. Started now, all of it would be readable and writable " +
		"by anything that can reach the bind address.\n" +
		"journal.db is shared and every personal row has an Account owner, but owning a row is not " +
		"authorizing a request, so there is deliberately no flag, header, query parameter, or config " +
		"key that names the Account instead of authenticating one.\n" +
		"Until browser login and the protected personal APIs land, use the CLI, which takes an " +
		"explicit owner: `flip run --user <id>` and `flip grade --user <id>` (ids come from " +
		"`flip accounts list`). Market-only work -- `flip collect`, `flip backtest`, `flip explain` " +
		"-- is unaffected.",
)
