package web

import (
	"context"
	"net/http"

	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/mail"
)

// deliverActionLink mails the link for an action that just committed and
// settles what the transport's answer means for it. The public routes that
// call it answer the same generic 202 whatever happens here, because an
// address that holds no Account never reaches a transport: any status that
// depended on delivery would tell a submitter which addresses do.
//
// Issuing the action superseded the Account's older links of its purpose,
// and one of them may already be in the inbox. When the relay definitely did
// not take the message, nobody holds the new token, so the action is
// withdrawn and those older links are usable again. When the outcome is
// uncertain the message may have arrived, so the new action stays the live
// one, exactly as if it had been accepted.
func (s *Server) deliverActionLink(r *http.Request, j *journal.Journal, issued journal.IssuedAction, to string) {
	outcome := mail.DeliveryFailed
	link, err := s.mail.Links.Link(issued.Purpose, issued.Token)
	if err != nil {
		s.logger.Printf("flip web: render %s link: %v", issued.Purpose, err)
	} else {
		err = s.mail.Transport.Send(r.Context(), mail.Message{To: to, Kind: mail.Kind(issued.Purpose), Link: link})
		outcome = mail.OutcomeOf(err)
	}

	switch outcome {
	case mail.DeliveryAccepted:
		if err := j.AccountActions().MarkDelivered(context.WithoutCancel(r.Context()), issued.Action); err != nil {
			s.logger.Printf("flip web: record accepted %s action: %v", issued.Purpose, err)
		}
	case mail.DeliveryUncertain:
		if markErr := j.AccountActions().MarkDelivered(context.WithoutCancel(r.Context()), issued.Action); markErr != nil {
			s.logger.Printf("flip web: record uncertain %s action: %v", issued.Purpose, markErr)
		}
		s.logger.Printf("flip web: send %s link: %v; it stays the live link", issued.Purpose, err)
	case mail.DeliveryFailed:
		s.logger.Printf("flip web: send %s link: %v; restoring earlier links", issued.Purpose, err)
		// Detached from the request: a client that hung up must not leave
		// the earlier links dead for a message that never left.
		if err := j.AccountActions().WithdrawUndelivered(context.WithoutCancel(r.Context()),
			issued.Action, nowMS()); err != nil {
			s.logger.Printf("flip web: withdraw undelivered %s action: %v", issued.Purpose, err)
		}
	}
}
