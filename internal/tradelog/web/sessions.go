package web

// sessions.go wires github.com/alexedwards/scs/v2 to internal/journal's
// browser_sessions table. It deliberately keeps SCS's own lifecycle primitives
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

	"github.com/zachjustice/quality-flipping-algorithm/internal/auth"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// sessionIdleTimeout and sessionAbsoluteLifetime are the fixed Browser
// session bounds: 24h idle and 30d absolute expiry. Both are
// SCS's own SessionManager knobs (IdleTimeout, Lifetime) -- see
// newSessionManager -- so the arithmetic that combines them (the effective
// expiry is min(absolute deadline, now+idle), recomputed every Commit) is
// SCS's, not this package's.
const (
	sessionIdleTimeout      = 24 * time.Hour
	sessionAbsoluteLifetime = 30 * 24 * time.Hour
)

// browserSessionCookieName is defined in policy.go; reused here as the SCS
// cookie name so the value policy.go's ambiguous-credential check recognizes
// is the exact same cookie this file issues.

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
	// presented cookie value, satisfying the "Hash every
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
// because it must open the SAME lazily-opened pool the personal repositories
// use (see Server.rawJournal) -- constructing this adapter happens once in NewServer,
// before any journal.db access has been attempted.
type sessionStore struct {
	journal func() (*journal.Journal, error)
}

func newSessionStore(s *Server) *sessionStore {
	return &sessionStore{journal: s.rawJournal}
}

func (st *sessionStore) sessions() (*journal.Sessions, error) {
	j, err := st.journal()
	if err != nil {
		return nil, err
	}
	return j.Sessions(), nil
}

func (st *sessionStore) Find(tokenHash string) ([]byte, bool, error) {
	return st.FindCtx(context.Background(), tokenHash)
}

func (st *sessionStore) FindCtx(ctx context.Context, tokenHash string) ([]byte, bool, error) {
	sessions, err := st.sessions()
	if err != nil {
		return nil, false, err
	}
	return sessions.Find(ctx, tokenHash, nowMS())
}

func (st *sessionStore) Commit(tokenHash string, data []byte, expiry time.Time) error {
	return st.CommitCtx(context.Background(), tokenHash, data, expiry)
}

type browserLoginKey struct{}

// CommitCtx is where a session's SCS-encoded values map becomes
// browser_sessions' real user_id/authenticated_at_ms columns. SCS's
// GobCodec (this codebase's default and only codec -- newSessionManager
// never overrides Codec) is a documented, exported encoding
// (deadline + map[string]interface{}), so decoding it back here to read the
// two well-known keys login's Put calls set (sessionValueUserID,
// sessionValueAuthenticatedAtMs) is reading SCS's own wire format, not
// reaching past an abstraction boundary it didn't intend to expose.
//
// The password proof is separate from those values. It exists only for
// the duration of a login and never enters the encoded session.
func (st *sessionStore) CommitCtx(ctx context.Context, tokenHash string, data []byte, expiry time.Time) error {
	sessions, err := st.sessions()
	if err != nil {
		return err
	}
	owner, err := decodeSessionOwner(data)
	if err != nil {
		return err
	}
	if login, ok := ctx.Value(browserLoginKey{}).(*journal.BrowserLogin); ok {
		if owner == nil {
			return auth.ErrInvalidCredentials
		}
		owner.Login = login
	}
	return sessions.Commit(ctx, tokenHash, data, nowMS(), expiry.UnixMilli(), owner, "Browser")
}

func (st *sessionStore) Delete(tokenHash string) error {
	return st.DeleteCtx(context.Background(), tokenHash)
}

// RenewToken calls DeleteCtx before it generates the replacement token.
// Defer this tombstone to the login transaction. Logout is immediate.
func (st *sessionStore) DeleteCtx(ctx context.Context, tokenHash string) error {
	if login, ok := ctx.Value(browserLoginKey{}).(*journal.BrowserLogin); ok {
		login.PreviousTokenHash = tokenHash
		return nil
	}
	sessions, err := st.sessions()
	if err != nil {
		return err
	}
	return sessions.Revoke(ctx, tokenHash, nowMS())
}

// A pre-authentication session has no user ID. Refuse malformed ownership
// so a blob containing an identity can never be saved as an unowned session.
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
		return nil, auth.ErrInvalidCredentials
	}
	authAtMs, ok := values[sessionValueAuthenticatedAtMs].(int64)
	if !ok {
		return nil, auth.ErrInvalidCredentials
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
