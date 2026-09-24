package mail

// limits.go is the bounded abuse gate behind issue #73's "Public send
// attempts are limited to three per rolling hour independently by trusted
// client address and keyed normalized-email hash" acceptance criterion. It
// wires internal/ratelimit's bounded, keyed registries exactly the way
// internal/tradelog/web's limits.go wires login's -- two independent
// registries, both of which must admit an attempt -- so the token-bucket
// arithmetic and eviction/capacity bounds live in one place
// (internal/ratelimit) rather than being reimplemented here.
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"time"

	"golang.org/x/time/rate"

	"github.com/zachjustice/osrs-trader/internal/ratelimit"
)

// sendAddrLimiterConfig and sendEmailLimiterConfig are the fixed, reviewed
// three-per-rolling-hour schedule this issue fixes -- never operator- or
// request-configurable.
var (
	sendAddrLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Hour / 3), Burst: 3,
		IdleTTL: 2 * time.Hour, MaxKeys: 10_000,
	}
	sendEmailLimiterConfig = ratelimit.Config{
		Rate: rate.Every(time.Hour / 3), Burst: 3,
		IdleTTL: 2 * time.Hour, MaxKeys: 10_000,
	}
)

// Limiters is the two independent bounded registries a public lifecycle
// mail-send attempt must pass. A caller (the lifecycle feature's HTTP
// handler) takes ByAddr keyed by a client address already resolved through
// trusted-proxy logic -- never a raw header -- and ByEmail keyed by
// EmailKey's output, exactly as internal/tradelog/web's handleLogin takes
// its own loginIP/loginEmail registries in sequence: both gates must admit,
// checked one after the other, so a request that fails the first never
// consumes the second's budget.
type Limiters struct {
	ByAddr  *ratelimit.Registry
	ByEmail *ratelimit.Registry

	emailHashKey []byte
}

// NewLimiters builds a Limiters keyed by emailHashKey (Config.EmailHashKey).
func NewLimiters(emailHashKey []byte) *Limiters {
	return &Limiters{
		ByAddr:       ratelimit.NewRegistry(sendAddrLimiterConfig),
		ByEmail:      ratelimit.NewRegistry(sendEmailLimiterConfig),
		emailHashKey: emailHashKey,
	}
}

// EmailKey derives ByEmail's registry key from a normalized email lookup
// key (auth.NormalizedEmail.Key): HMAC-SHA256 keyed by the deployment's
// EmailHashKey, base64-encoded. A registry keyed by this value can never be
// reversed back to the raw address without that key, so limiter state never
// retains a raw submitted email -- only an unlinkable identity for this one
// purpose. It takes a string rather than a *http.Request or raw header, so
// there is no parameter through which an untrusted forwarding header could
// rotate the key.
func (l *Limiters) EmailKey(normalizedEmailKey string) string {
	return hashedKey(l.emailHashKey, normalizedEmailKey)
}

// AllowSend takes both budgets for one send attempt and reports the first
// refusal, keyed by a client address already resolved through trusted-proxy
// logic and a normalized email lookup key this method hashes itself.
//
// The two-gate ordering is here rather than in each caller because getting
// it wrong is not a style mistake: a caller that consumed only the budget
// belonging to the path it took would turn the remaining budget into the
// oracle the lifecycle endpoints exist to deny (issue #75 -- a client that
// could still make a fourth request in an hour would have learned that the
// address it named is already registered). Callers therefore take this
// BEFORE deciding whether a message actually follows, and take it
// identically on every branch.
func (l *Limiters) AllowSend(clientAddr, normalizedEmailKey string, now time.Time) ratelimit.Result {
	if res := l.ByAddr.Take(clientAddr, now); !res.Allowed {
		return res
	}
	return l.ByEmail.Take(l.EmailKey(normalizedEmailKey), now)
}

func hashedKey(hmacKey []byte, value string) string {
	mac := hmac.New(sha256.New, hmacKey)
	mac.Write([]byte(value))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
