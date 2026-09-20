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
)

// limiters is the three independent registries a Server holds for its whole
// lifetime: two for login (client address, keyed email hash -- "both must
// admit the attempt") and one for authenticated Account/session mutations,
// exercised in this slice by logout (issue #29 acceptance criteria:
// "requiring subsequent session
// mutations to use it").
type limiters struct {
	loginIP      *ratelimit.Registry
	loginEmail   *ratelimit.Registry
	accountMuts  *ratelimit.Registry
	emailHashKey []byte
}

func newLimiters(emailHashKey []byte) *limiters {
	return &limiters{
		loginIP:      ratelimit.NewRegistry(loginIPLimiterConfig),
		loginEmail:   ratelimit.NewRegistry(loginEmailLimiterConfig),
		accountMuts:  ratelimit.NewRegistry(accountLimiterConfig),
		emailHashKey: emailHashKey,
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
