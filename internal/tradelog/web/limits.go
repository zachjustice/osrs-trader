package web

// limits.go is issue #29's bounded abuse limiting
// (issue #29 acceptance criteria: "Limit login independently by
// client address and a server-keyed hash of normalized email to five
// attempts per minute with burst five ... Provide the shared authenticated
// Account/session-mutation limiter at 30 per minute per Account"). It wires
// internal/ratelimit's bounded, keyed registries; the actual token-bucket
// arithmetic lives there, not here.
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"golang.org/x/time/rate"

	"github.com/zachjustice/osrs-trader/internal/ratelimit"
)

// loginLimiterConfig and accountLimiterConfig are the fixed, reviewed
// schedules issue #29 fixes -- never operator- or request-configurable, so
// nothing here reads config.OperatorKeys.
var (
	loginIPLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 5), Burst: 5,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	loginEmailLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 5), Burst: 5,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	accountLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 30), Burst: 30,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// actionRedeemLimiterConfig bounds the PUBLIC endpoints that consume a
	// single-use Account action token, keyed by trusted client address
	// (issue #75's POST /api/auth/email/change-confirm; the verification
	// and reset redemptions of issues #77 and #78 join it). It is looser
	// than login's because a person following a mailed link may legitimately
	// retry a few times, and because the token's own 256 bits -- not this
	// limiter -- are what put forging one out of reach.
	actionRedeemLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// authorizeStartLimiterConfig bounds issue #89's GET /api/auth/authorize,
	// keyed by trusted client address. That route is unlike every other
	// public one here: it needs no credential of any kind, and a valid
	// request WRITES -- one unowned pending row per call. Without a budget,
	// an anonymous caller alone decides how fast the shared journal grows.
	//
	// It is deliberately its own registry rather than a share of
	// actionRedeem's: a redemption attempt and a request creation are
	// different costs, and neither should be able to exhaust the other's
	// budget. The schedule matches actionRedeem's for the same reason --
	// a person retrying an authorization a few times is ordinary -- and
	// together with the 30-minute expiry that PluginAuthorizations.Create
	// now collects, it is what bounds the pending population: at most
	// 10/minute per address can be admitted, and nothing admitted more
	// than 30 minutes ago is still stored.
	authorizeStartLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// previewAccountLimiterConfig and previewAddressLimiterConfig bound issue
	// #90's GET /api/auth/authorize/preview, independently keyed by the
	// verified Browser Principal's Account and by trusted client address --
	// both must admit the attempt, the same "two independent budgets" shape
	// login uses. A preview costs the journal no write, but it is still the
	// one thing this route must bound: it resolves requested_device_id
	// against the caller's own Account, and a caller with an unlimited
	// number of attempts could otherwise use the resulting
	// none/reauthorization/revoked signal to enumerate every device UUID
	// that Account holds. Matching actionRedeem's schedule is deliberate for
	// the same reason as that limiter's own doc comment: a person retrying a
	// few times (a stale tab, a slow paste of the request id) is ordinary.
	previewAccountLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	previewAddressLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// tokenExchangeLimiterConfig bounds issue #92's POST /api/auth/token,
	// keyed by trusted client address -- the only key it HAS, since the whole
	// point of that route is that the submitted code, not any pre-existing
	// credential, is what names an Account. Like authorizeStart it is its own
	// registry rather than a share of another: an exchange attempt and a
	// request creation are different costs, and neither should be able to
	// exhaust the other's budget.
	//
	// The code's own 256 bits -- not this limiter -- are what put guessing one
	// out of reach, exactly as with actionRedeem's mailed tokens. What the
	// budget bounds is the WORK a caller can demand: each attempt takes
	// SQLite's write lock through BEGIN IMMEDIATE. The schedule matches
	// actionRedeem's for the same reason that one gives: a Plugin retrying a
	// lost or interrupted exchange a few times is ordinary behavior.
	tokenExchangeLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// tokenRefreshLimiterConfig bounds the refresh_token grant of the same
	// route, keyed by trusted client address for the same reason. It is its
	// own registry so routine refreshes and bounded retries from installations
	// behind one address cannot spend the Connect budget, and the reverse.
	// Twenty sessions may share one Account and many Accounts may sit behind
	// one address. A burst covers concurrent hourly renewals plus one bounded
	// recovery retry per client while the sustained rate still bounds writes.
	tokenRefreshLimiterConfig = ratelimit.Config{
		Rate: rate.Every(3 * time.Second), Burst: 64,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// tokenRevokeLimiterConfig bounds POST /api/auth/revoke (issue #236),
	// keyed by trusted client address: like the grants, the presented refresh
	// credential is the only identity the request has. A Plugin sends one
	// revocation per Log out; the burst leaves room for several installations
	// behind one address, and its own registry keeps logout from spending the
	// refresh or Connect budgets, or the reverse.
	tokenRevokeLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// uploadDeviceLimiterConfig and uploadAccountLimiterConfig are api.md
	// step 06's Offer upload budgets (issue #120): 12/min with burst 4 per
	// Linked device, and 60/min per Account, both shared by POST /api/offers
	// and POST /api/offer-observations and both of which must admit an upload.
	uploadDeviceLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 12), Burst: 4,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	uploadAccountLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 60), Burst: 60,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// preferencesWriteLimiterConfig is issue #142's PUT /api/preferences
	// budget: 30 per minute per Account, keyed by the Principal's Account so
	// every Browser session of one Account shares it. It is its own registry,
	// not a share of accountMuts, so saving preferences cannot exhaust the
	// session/profile mutation budget or the reverse.
	preferencesWriteLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 30), Burst: 30,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// recommendationLimiterConfig is issue #159's POST /api/recommendations
	// allowance: 60 new requests per minute with burst 10, keyed by the
	// Principal's Account so every Browser and Plugin session of one Account
	// shares it. Only a new logical request is charged; a retry answered from
	// its stored response never reaches it. Its own registry, so creating
	// Recommendations and every other budget cannot exhaust each other.
	recommendationLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 60), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// decisionLimiterConfig is issue #163's POST /api/decisions allowance: 60
	// requests per minute per Account, keyed by the Principal's Account so
	// every Browser and Plugin session of one Account shares it. Every request
	// that passes authorization spends a token, a retry included. Its own
	// registry, so recording Decisions and every other budget cannot exhaust
	// each other.
	decisionLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 60), Burst: 60,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// quoteLimiterConfig is issue #162's GET /api/quote/{item_id} allowance:
	// 30 per minute with burst 10, keyed by the Principal's Account so every
	// Browser and Plugin session of one Account shares it. Burst 10 covers
	// one cold request for each of the eight Slots at once, and 30 per minute
	// a per-item refresh of each Slot once a minute, so the Sidebar never
	// limits itself. Every Quote that needs an on-demand evaluation spends a
	// token, answered from the generation's cache or not
	// (quote_evaluations.go); a Snapshot hit costs no market work and spends
	// none. Its own registry, so Quotes and every other budget cannot exhaust
	// each other.
	quoteLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 30), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// detectionLimiterConfig is POST /api/character-detections' allowance: 30
	// per minute with burst 10, keyed by the Principal's Account so every
	// RuneLite window of one Account shares it. A Plugin detects once per
	// login and again on a world hop, so the burst covers several windows
	// logging in together. Its own registry, so detection and every other
	// budget cannot exhaust each other.
	detectionLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 30), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
	// clientErrorLimiterConfig bounds POST /api/client-errors per trusted
	// client address. The client sends at most a handful of reports per
	// document, so the budget only binds a caller forwarding junk to the
	// provider, whose quota is shared by every Account.
	clientErrorLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Minute / 10), Burst: 10,
		IdleTTL: 10 * time.Minute, MaxKeys: 10_000,
	}
)

// limiters is the independent registries a Server holds for its whole
// lifetime: two for login (client address, keyed email hash -- "both must
// admit the attempt"), one shared by authenticated Account/session
// mutations (logout, targeted session revocation, profile and email-change
// requests), one for the public action-token redemptions, one for the
// public, credential-free authorization-request creation, two for the
// Browser preview of one such request, one for the public,
// form-encoded PKCE code exchange, two for Offer uploads, one for
// preferences writes, one for new Recommendation requests, and one for
// Decision requests, one for on-demand Quotes, one for Character detections,
// and one for browser failure reports.
//
// The per-message send budgets an outgoing lifecycle mail must also pass
// are deliberately NOT here: they belong to the delivery boundary that
// owns what "a send attempt" means (internal/mail's Limiters, reached
// through Server.mail).
type limiters struct {
	loginIP        *ratelimit.Registry
	loginEmail     *ratelimit.Registry
	accountMuts    *ratelimit.Registry
	actionRedeem   *ratelimit.Registry
	authorizeStart *ratelimit.Registry
	previewAccount *ratelimit.Registry
	previewAddress *ratelimit.Registry
	tokenExchange  *ratelimit.Registry
	tokenRefresh   *ratelimit.Registry
	tokenRevoke    *ratelimit.Registry
	uploadDevice   *ratelimit.Registry
	uploadAccount  *ratelimit.Registry
	prefsWrite     *ratelimit.Registry
	recommend      *ratelimit.Registry
	decisions      *ratelimit.Registry
	quotes         *ratelimit.Registry
	detections     *ratelimit.Registry
	clientErrors   *ratelimit.Registry
	emailHashKey   []byte
}

func newLimiters(emailHashKey []byte) *limiters {
	return &limiters{
		loginIP:        ratelimit.NewRegistry(loginIPLimiterConfig),
		loginEmail:     ratelimit.NewRegistry(loginEmailLimiterConfig),
		accountMuts:    ratelimit.NewRegistry(accountLimiterConfig),
		actionRedeem:   ratelimit.NewRegistry(actionRedeemLimiterConfig),
		authorizeStart: ratelimit.NewRegistry(authorizeStartLimiterConfig),
		previewAccount: ratelimit.NewRegistry(previewAccountLimiterConfig),
		previewAddress: ratelimit.NewRegistry(previewAddressLimiterConfig),
		tokenExchange:  ratelimit.NewRegistry(tokenExchangeLimiterConfig),
		tokenRefresh:   ratelimit.NewRegistry(tokenRefreshLimiterConfig),
		tokenRevoke:    ratelimit.NewRegistry(tokenRevokeLimiterConfig),
		uploadDevice:   ratelimit.NewRegistry(uploadDeviceLimiterConfig),
		uploadAccount:  ratelimit.NewRegistry(uploadAccountLimiterConfig),
		prefsWrite:     ratelimit.NewRegistry(preferencesWriteLimiterConfig),
		recommend:      ratelimit.NewRegistry(recommendationLimiterConfig),
		decisions:      ratelimit.NewRegistry(decisionLimiterConfig),
		quotes:         ratelimit.NewRegistry(quoteLimiterConfig),
		detections:     ratelimit.NewRegistry(detectionLimiterConfig),
		clientErrors:   ratelimit.NewRegistry(clientErrorLimiterConfig),
		emailHashKey:   emailHashKey,
	}
}

// hashedEmailKey is the "server-keyed hash of normalized email" issue #29
// requires for login-limiter identity: HMAC-SHA256 keyed by the deployment's
// CookieHashKey (SecurityConfig -- see that field's doc comment, which
// reserved this key for exactly this, its first real consumer), base64-
// encoded. A registry keyed by this value can never be reversed back to the
// raw address without the key, so limiter state never retains a raw
// submitted email -- only an unlinkable identity for that one purpose.
func hashedEmailKey(hmacKey []byte, normalizedEmailKey string) string {
	mac := hmac.New(sha256.New, hmacKey)
	mac.Write([]byte(normalizedEmailKey))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
