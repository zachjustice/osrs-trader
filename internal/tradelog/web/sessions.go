package web

// sessions.go wires github.com/alexedwards/scs/v2 (the pinned choice,
// plans/userlogin/README.md) to internal/journal's browser_sessions table
// for issue #29 (T2). It deliberately keeps SCS's own lifecycle primitives
// -- token generation, idle/absolute expiry arithmetic, cookie rotation --
// rather than reimplementing any of them; the only code here is the
// scs.Store adapter SCS needs to persist through this database instead of
// its own in-memory default.
//
// The split between this file and internal/journal/sessions.go is the same
// split every other repository in this codebase draws: internal/journal
// owns the SQL and the transactional atomicity/capacity/revocation
// invariants (see that file's doc comment), and this file owns translating
// SCS's Store contract into calls against it. Neither file knows the
// other's internals beyond that boundary.
import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"time"

	"github.com/alexedwards/scs/v2"

	"github.com/zachjustice/osrs-trader/internal/auth"
	"github.com/zachjustice/osrs-trader/internal/journal"
)

// sessionIdleTimeout and sessionAbsoluteLifetime are api.md step 03's fixed
// Browser session bounds: "24h idle and 30d absolute expiry". Both are
// SCS's own SessionManager knobs (IdleTimeout, Lifetime) -- see
// newSessionManager -- so the arithmetic that combines them (the effective
// expiry is min(absolute deadline, now+idle), recomputed every Commit) is
// SCS's, not this package's.
const (
	sessionIdleTimeout      = 24 * time.Hour
	sessionAbsoluteLifetime = 30 * 24 * time.Hour
)

// browserSessionCookieName is defined in policy.go (T1); reused here as the
// SCS cookie name so the value T1's ambiguous-credential check recognizes is
// the exact same cookie this file issues.

// sessionValueUserID and sessionValueAuthenticatedAtMs are the two
// scs.SessionManager values login's Put calls set together, and the
// exported keys this file's sessionStore.CommitCtx decodes back out of the
// opaque data blob to populate browser_sessions' real user_id/
// authenticated_at_ms columns (see that method's doc comment). Nothing else
// in this codebase reads or writes session values under these keys.
const (
	sessionValueUserID            = "user_id"
	sessionValueAuthenticatedAtMs = "authenticated_at_ms"
)

// newSessionManager builds the one *scs.SessionManager a Server uses for the
// life of the process. store is this file's own adapter (below).
func newSessionManager(store scs.Store) *scs.SessionManager {
	m := scs.New()
	m.Store = store
	m.IdleTimeout = sessionIdleTimeout
	m.Lifetime = sessionAbsoluteLifetime
	// HashTokenInStore is SCS's own reviewed hashing (SHA-256, see
	// github.com/alexedwards/scs/v2's data.go hashToken): every Find/Commit/
	// Delete this adapter receives is already given the hash, never the
	// presented cookie value, satisfying issue #29's "Hash every
	// presented token before lookup/write" without this codebase inventing
	// its own token protocol.
	m.HashTokenInStore = true
	m.Cookie = scs.SessionCookie{
		Name:     browserSessionCookieName,
		Path:     "/",
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
		Persist:  true,
		// Domain intentionally left "" -- the __Host- cookie prefix (see
		// policy.go's browserSessionCookieName) forbids a Domain attribute
		// outright; the browser refuses to set the cookie if one is present.
	}
	return m
}

// sessionStore adapts internal/journal's unscoped Sessions repository into
// scs.Store and scs.CtxStore. journal() is late-bound (a func, not a field)
// because it must open the SAME lazily-opened pool journalHandle uses (see
// Server.rawJournalCtx) -- constructing this adapter happens once in NewServer,
// before any journal.db access has been attempted.
type sessionStore struct {
	journal func(context.Context) (*journal.Journal, error)
}

func newSessionStore(s *Server) *sessionStore {
	return &sessionStore{journal: s.rawJournalCtx}
}

func (st *sessionStore) sessions(ctx context.Context) (*journal.Sessions, error) {
	j, err := st.journal(ctx)
	if err != nil {
		return nil, err
	}
	return j.Sessions(), nil
}

func (st *sessionStore) Find(tokenHash string) ([]byte, bool, error) {
	return st.FindCtx(context.Background(), tokenHash)
}

func (st *sessionStore) FindCtx(ctx context.Context, tokenHash string) ([]byte, bool, error) {
	sessions, err := st.sessions(ctx)
	if err != nil {
		return nil, false, err
	}
	return sessions.Find(ctx, tokenHash, nowMS())
}

func (st *sessionStore) Commit(tokenHash string, data []byte, expiry time.Time) error {
	return st.CommitCtx(context.Background(), tokenHash, data, expiry)
}

// CommitCtx is where a session's SCS-encoded values map becomes
// browser_sessions' real user_id/authenticated_at_ms columns. SCS's
// GobCodec (this codebase's default and only codec -- newSessionManager
// never overrides Codec) is a documented, exported encoding
// (deadline + map[string]interface{}), so decoding it back here to read the
// two well-known keys login's Put calls set (sessionValueUserID,
// sessionValueAuthenticatedAtMs) is reading SCS's own wire format, not
// reaching past an abstraction boundary it didn't intend to expose.
//
// This is what makes the owner attach ATOMIC with the data/expiry write
// (issue #29 acceptance criteria: "authenticated saves require Account ownership and
// authentication time together"): both arrive in the same []byte, decoded
// and written in the one SQL statement journal.Sessions.Commit executes,
// rather than a second UPDATE issued afterward from here.
func (st *sessionStore) CommitCtx(ctx context.Context, tokenHash string, data []byte, expiry time.Time) error {
	sessions, err := st.sessions(ctx)
	if err != nil {
		return err
	}
	owner, err := decodeSessionOwner(data)
	if err != nil {
		return err
	}
	return sessions.Commit(ctx, tokenHash, data, nowMS(), expiry.UnixMilli(), owner, "Browser")
}

func (st *sessionStore) Delete(tokenHash string) error {
	return st.DeleteCtx(context.Background(), tokenHash)
}

// DeleteCtx tombstones rather than physically deletes (see
// journal.Sessions.Revoke), so both SCS's RenewToken (rotating away a
// pre-auth or superseded session at login) and this package's own logout
// handler (calling scs.SessionManager.Destroy) revoke through this ONE
// path, uniformly, regardless of whether the session being replaced was
// pre-auth or already authenticated.
func (st *sessionStore) DeleteCtx(ctx context.Context, tokenHash string) error {
	sessions, err := st.sessions(ctx)
	if err != nil {
		return err
	}
	return sessions.Revoke(ctx, tokenHash, nowMS())
}

// decodeSessionOwner extracts a *journal.SessionOwner from an SCS-encoded
// data blob, or nil if it carries no sessionValueUserID -- the ordinary
// shape for a pre-authentication session (GET /api/auth/csrf, an
// unauthenticated GET /api/auth/login attempt before its POST). A value
// present but not a string/int64 of the expected shape is treated as absent
// rather than erroring: this file is the only writer of these two keys, so
// that shape mismatch cannot happen outside a bug in this same file, and
// failing an otherwise-valid idle-refresh commit over it would be the wrong
// trade.
func decodeSessionOwner(data []byte) (*journal.SessionOwner, error) {
	_, values, err := scs.GobCodec{}.Decode(data)
	if err != nil {
		return nil, err
	}
	rawUserID, ok := values[sessionValueUserID]
	if !ok {
		return nil, nil
	}
	userID, ok := rawUserID.(string)
	if !ok || userID == "" {
		return nil, nil
	}
	authAtMs, ok := values[sessionValueAuthenticatedAtMs].(int64)
	if !ok {
		return nil, nil
	}
	return &journal.SessionOwner{UserID: auth.UserID(userID), AuthenticatedAtMs: authAtMs}, nil
}

// sessionTokenHash mirrors SCS's documented HashTokenInStore transform so
// the session-management API can identify the current metadata row without
// exposing either the usable cookie token or its hash outside the lifecycle
// adapter/repository boundary.
func sessionTokenHash(token string) string {
	hash := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(hash[:])
}
