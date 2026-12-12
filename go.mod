module github.com/zachjustice/osrs-trader

go 1.26.12

require (
	filippo.io/age v1.3.2
	github.com/alexedwards/scs/v2 v2.9.0
	github.com/google/uuid v1.6.0
	github.com/gorilla/csrf v1.7.3
	github.com/spf13/cobra v1.10.2
	github.com/stripe/stripe-go/v86 v86.4.2
	github.com/swaggo/http-swagger v1.3.4
	github.com/swaggo/swag v1.16.6
	github.com/wneessen/go-mail v0.8.1
	golang.org/x/crypto v0.55.0
	golang.org/x/time v0.16.0
	gopkg.in/yaml.v3 v3.0.1
	modernc.org/sqlite v1.57.0
)

require (
	filippo.io/edwards25519 v1.2.0 // indirect
	filippo.io/hpke v0.4.0 // indirect
	filippo.io/nistec v0.0.4 // indirect
	github.com/KyleBanks/depth v1.2.1 // indirect
	github.com/dustin/go-humanize v1.0.1 // indirect
	github.com/go-openapi/jsonpointer v0.19.5 // indirect
	github.com/go-openapi/jsonreference v0.20.0 // indirect
	github.com/go-openapi/spec v0.20.6 // indirect
	github.com/go-openapi/swag v0.19.15 // indirect
	github.com/gorilla/securecookie v1.1.2 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/josharian/intern v1.0.0 // indirect
	github.com/mailru/easyjson v0.7.6 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/ncruces/go-strftime v1.0.0 // indirect
	github.com/remyoudompheng/bigfft v0.0.0-20230129092748-24d4a6f8daec // indirect
	github.com/spf13/pflag v1.0.9 // indirect
	github.com/swaggo/files v0.0.0-20220610200504-28940afbdbfe // indirect
	golang.org/x/mod v0.38.0 // indirect
	golang.org/x/net v0.58.0 // indirect
	golang.org/x/sync v0.22.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
	golang.org/x/term v0.45.0 // indirect
	golang.org/x/text v0.41.0 // indirect
	golang.org/x/tools v0.49.0 // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
	modernc.org/libc v1.74.4 // indirect
	modernc.org/mathutil v1.7.1 // indirect
	modernc.org/memory v1.11.0 // indirect
)

// Hold x/tools at the version main already built with. Adding go-mail put
// golang.org/x/text into the build graph for the first time (go-mail/smtp ->
// x/text/secure/precis); MVS then raises x/text to v0.41.0, because
// x/crypto v0.55.0 requires it, and x/text v0.41.0 in turn requires
// x/tools v0.48.0.
//
// That bump is not inert. In v0.48.0 golang.org/x/tools/imports -- which
// `flip` links through swaggo/swag -- started pulling in internal/modindex,
// whose package-level IndexDir initializer runs
// os.MkdirAll(os.UserCacheDir()/"goimports") at process start. Every `flip`
// invocation would then create $HOME/Library/Caches/goimports before doing
// any work, which is wrong for a CLI on its own terms and breaks the e2e
// assertions that a refused command leaves the filesystem byte-identical
// (the harness points HOME at the test workdir).
//
// Pinning the version instead of replacing it would mean downgrading
// x/crypto to v0.54.0, below what main builds with; that trade is worse.
// Remove this once x/tools no longer links the index cache into
// x/tools/imports, or once `flip` stops linking swag's parser.
replace golang.org/x/tools => golang.org/x/tools v0.47.0

tool (
	filippo.io/age/cmd/age
	filippo.io/age/cmd/age-keygen
)
