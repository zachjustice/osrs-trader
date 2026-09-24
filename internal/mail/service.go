package mail

// service.go composes this package's three independently-testable pieces --
// the Transport, the canonical LinkBuilder, and the abuse Limiters -- into
// the one value a lifecycle feature holds.
//
// It exists because all three are derived from the SAME deployment Config
// and are useless apart: a transport with no link builder can only send a
// message with no link, and a link builder with no limiter is an
// unmetered way to mail an attacker-chosen address. Handing a server one
// Service rather than three fields is what keeps "configured" a single,
// checkable state (see Configured) instead of four combinations a handler
// would have to reason about.

// Service is the composed mail boundary one `flip web` process holds for
// its lifetime.
//
// Its zero value is the legitimate "this deployment has no mail
// configured" state, which Configured reports and which the lifecycle
// endpoints answer with a uniform 503 (api.md step 04: "SMTP configuration
// is mandatory for registration to become available; missing transport
// gives uniform 503"). It is a struct of exported fields rather than an
// opaque type so a test can substitute a Sink for Transport while keeping
// the real LinkBuilder and Limiters.
type Service struct {
	Transport Transport
	Links     LinkBuilder
	Limits    *Limiters
}

// NewService builds the production Service from cfg: an SMTPTransport, a
// LinkBuilder fixed to the canonical origin, and Limiters keyed by the
// deployment's email hash key. cfg must have come from LoadConfig, whose
// validation this repeats only where a later mistake would otherwise
// produce a silently useless value (an unvalidated origin becoming an
// empty link prefix).
func NewService(cfg Config) (Service, error) {
	links, err := NewLinkBuilder(cfg.Origin)
	if err != nil {
		return Service{}, err
	}
	return Service{
		Transport: NewSMTPTransport(cfg),
		Links:     links,
		Limits:    NewLimiters(cfg.EmailHashKey),
	}, nil
}

// Configured reports whether this Service can actually deliver a message.
// A caller that finds it false must answer the same way for every
// lifecycle route, rather than half-performing an operation whose proof
// cannot be delivered.
func (s Service) Configured() bool {
	return s.Transport != nil && s.Limits != nil && s.Links.origin != ""
}
