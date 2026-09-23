package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"
)

// ActionPurpose is what a single-use Account action authorizes its bearer to
// do, and the whole of that authority: a token minted to verify an email
// address can do nothing else, in particular not reset a password.
//
// The four values here are exactly account_actions.purpose's CHECK
// constraint (plans/userlogin/contracts/schema.md step 04). They are
// declared together so the table reaches its shared target shape once,
// rather than gaining a value per lifecycle feature -- but "declared" is not
// "issued": see Issuable.
type ActionPurpose string

const (
	// ActionVerifyEmail proves that the Account controls the address it
	// registered with, and is what moves it out of pending status.
	ActionVerifyEmail ActionPurpose = "verify_email"
	// ActionResetPassword authorizes replacing a forgotten password without
	// an authenticated session.
	ActionResetPassword ActionPurpose = "reset_password"
	// ActionChangeEmail proves that the Account controls a PROPOSED address
	// before that address becomes its authoritative identity.
	ActionChangeEmail ActionPurpose = "change_email"
	// ActionReactivate is reserved for the privacy feature's reactivation
	// flow (issue #12). The vocabulary and the database constraint carry it
	// so the shared table is not altered again later; nothing issues or
	// redeems it, and Issuable reports false.
	ActionReactivate ActionPurpose = "reactivate"
)

// actionPolicy is everything that varies between purposes. Keeping the three
// facts in one table, rather than in three switch statements, is what makes
// "this purpose is not issuable" and "this purpose needs a target address"
// impossible to answer inconsistently.
type actionPolicy struct {
	// lifetime is how long after creation a token of this purpose remains
	// redeemable. plans/userlogin/contracts/api.md step 04 fixes these: a
	// day for the registration journey a person may finish tomorrow,
	// half an hour for the two that transfer control of an identity.
	lifetime time.Duration
	// requiresTarget is whether the action names an email address of its
	// own, separate from the Account's authoritative one. A change of email
	// is defined by its proposed target; a verification is defined by the
	// address it was sent to, so that an address changed in the meantime
	// cannot be verified by a link issued for the old one. A password reset
	// and a reactivation target nothing -- they act on the identity that
	// already exists.
	requiresTarget bool
	// issuable is whether this feature may mint a token of this purpose.
	issuable bool
}

var actionPolicies = map[ActionPurpose]actionPolicy{
	ActionVerifyEmail:   {lifetime: 24 * time.Hour, requiresTarget: true, issuable: true},
	ActionResetPassword: {lifetime: 30 * time.Minute, requiresTarget: false, issuable: true},
	ActionChangeEmail:   {lifetime: 30 * time.Minute, requiresTarget: true, issuable: true},
	ActionReactivate:    {lifetime: 0, requiresTarget: false, issuable: false},
}

// ActionPurposes is the closed vocabulary, in the order account_actions'
// purpose CHECK constraint lists it. The constraint is written out
// literally in internal/journal rather than generated from this slice --
// a schema that derived its own constraint from the code it constrains
// would check nothing -- and one of that package's tests proves the
// database accepts exactly these values and refuses every other.
func ActionPurposes() []ActionPurpose {
	return []ActionPurpose{ActionVerifyEmail, ActionResetPassword, ActionChangeEmail, ActionReactivate}
}

// Valid reports whether p is one of the four declared purposes.
func (p ActionPurpose) Valid() bool {
	_, ok := actionPolicies[p]
	return ok
}

// Issuable reports whether this feature may mint a token of this purpose.
// ActionReactivate is declared but not issuable; an unknown purpose is
// neither.
func (p ActionPurpose) Issuable() bool {
	return actionPolicies[p].issuable
}

// RequiresTarget reports whether an action of this purpose must carry a
// target email address, and -- because the rule is two-sided -- whether one
// of another purpose must not.
func (p ActionPurpose) RequiresTarget() bool {
	return actionPolicies[p].requiresTarget
}

// Lifetime is how long after creation an action of this purpose stays
// redeemable. An unknown or non-issuable purpose has no lifetime (0).
func (p ActionPurpose) Lifetime() time.Duration {
	return actionPolicies[p].lifetime
}

// ActionTokenBytes is the entropy behind one action token: 256 bits from the
// operating system's cryptographic source.
//
// The number is chosen against offline guessing rather than against online
// submission. A token is a bearer credential for an identity or credential
// change, it travels through email, and its digest is stored -- so the
// relevant attack is someone who has a copy of journal.db trying to find a
// preimage, not someone POSTing guesses at a rate limiter. 256 bits puts
// that permanently out of reach and costs 43 characters in a URL fragment.
const ActionTokenBytes = 32

// actionTokenLength is how many characters ActionTokenBytes becomes under
// raw (unpadded) base64url: ceil(32 * 4 / 3).
const actionTokenLength = 43

// ActionToken is the PLAINTEXT single-use token that reaches exactly one
// place -- the in-memory composition of the message that carries it -- and
// is never written anywhere. What the journal stores is Hash().
//
// It is a distinct type rather than a string so the ordinary accidents that
// leak a secret cannot happen quietly: String and GoString redact it, so no
// log line, error, or %v of a struct containing one can print it, and
// MarshalText refuses outright, so encoding/json fails loudly rather than
// putting a redeemable credential into a response body. Code that genuinely
// needs the characters -- building the URL fragment of an outgoing message,
// hashing it for lookup -- converts with an explicit string(token), which is
// visible in review in a way that fmt.Sprintf("%s", token) is not.
type ActionToken string

// actionTokenRedaction is what every rendering of an ActionToken shows
// instead of the token.
const actionTokenRedaction = "auth.ActionToken(redacted)"

// String satisfies fmt.Stringer with a redaction. fmt consults it for %v,
// %s, %q, %x and %X, including for a struct field of this type.
func (ActionToken) String() string { return actionTokenRedaction }

// GoString redacts the %#v rendering, which does not consult String.
func (ActionToken) GoString() string { return actionTokenRedaction }

// MarshalText refuses to serialize a plaintext token. It covers
// encoding/json, encoding/xml, and every other encoder that honours
// encoding.TextMarshaler: a token that reached a response body or an audit
// record would be a redeemable credential at rest, so this fails the encode
// rather than redacting silently and leaving a caller believing it sent
// something useful.
func (ActionToken) MarshalText() ([]byte, error) { return nil, ErrActionTokenNotSerializable }

// NewActionToken mints one token from the operating system's cryptographic
// random source. Entropy-source failure becomes a typed domain error whose
// text carries nothing from the source, exactly as it does for password
// salts.
func NewActionToken() (ActionToken, error) {
	raw := make([]byte, ActionTokenBytes)
	if _, err := readRandom(raw); err != nil {
		return "", &ActionTokenGenerationError{}
	}
	return ActionToken(base64.RawURLEncoding.EncodeToString(raw)), nil
}

// ParseActionToken validates a token somebody PRESENTED -- from a URL
// fragment, through a JSON body -- and returns it in the one spelling this
// package mints.
//
// It is deliberately strict and performs no trimming or case folding: a
// token is machine-generated and machine-submitted, so every deviation is
// either corruption or an attempt, and accepting variants would widen the
// set of strings that reach a digest lookup for no user benefit. The error
// carries no part of the rejected value, because unlike a mistyped account
// id a near-miss token is secret material.
//
// The alphabet is checked character by character rather than by attempting a
// decode: encoding/base64 SKIPS carriage returns and newlines while
// decoding (they are legal line breaks in the wire formats it was written
// for), so a decode-based check would accept a token carrying embedded
// whitespace as a spelling of the same digest input -- two different
// submitted strings hashing to two different digests, one of which happens
// to decode.
func ParseActionToken(raw string) (ActionToken, error) {
	if len(raw) != actionTokenLength {
		return "", ErrMalformedActionToken
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "", ErrMalformedActionToken
		}
	}
	if _, err := base64.RawURLEncoding.DecodeString(raw); err != nil {
		return "", ErrMalformedActionToken
	}
	return ActionToken(raw), nil
}

// Hash is the one-way digest the journal stores and looks up by.
//
// SHA-256 with no salt and no work factor, which is the right choice here
// and the wrong one for a password: the input is 256 uniformly random bits,
// so there is no dictionary to run and no need to slow an attacker who
// cannot enumerate the space at all, while lookup BY digest requires the
// mapping to be deterministic. Salting or stretching would buy nothing and
// would make redemption a table scan.
func (t ActionToken) Hash() ActionTokenHash {
	sum := sha256.Sum256([]byte(t))
	return ActionTokenHash(hex.EncodeToString(sum[:]))
}

// ActionTokenHash is the stored, non-redeemable form of an action token:
// lowercase hex of its SHA-256 digest. A copy of journal.db full of these
// authorizes nothing.
type ActionTokenHash string

// ErrMalformedActionToken is ParseActionToken's single refusal. Callers that
// redeem collapse it into their own generic invalid-action result, so that a
// malformed token and an unknown one are indistinguishable to a submitter.
var ErrMalformedActionToken = errors.New("auth: malformed action token")

// ErrActionTokenNotSerializable is MarshalText's refusal. It is a sentinel so
// a test (and a reviewer) can tell this deliberate refusal apart from an
// encoding failure.
var ErrActionTokenNotSerializable = errors.New("auth: an action token must not be serialized")

// ActionTokenGenerationError reports that the system could not obtain random
// bytes for a new action token. Like PasswordSaltError it exposes nothing
// from the entropy source.
type ActionTokenGenerationError struct{}

func (e *ActionTokenGenerationError) Error() string {
	return "auth: cannot generate action token"
}
