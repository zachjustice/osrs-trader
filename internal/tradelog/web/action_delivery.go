package web

import (
	"context"
	"sync"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/mail"
)

// At most one additional batch waits in memory. Jobs keep no request,
// session, password or rendered link. Workers exit when the queue empties.
type mailQueue struct {
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	limit   int
	running int
	waiting []mailJob
	workers sync.WaitGroup
}

type mailJob struct {
	issued   *journal.IssuedAction // nil for the token-free email-change advisory
	to       string
	deadline time.Time
}

func newMailQueue(limit int) *mailQueue {
	ctx, cancel := context.WithCancel(context.Background())
	return &mailQueue{ctx: ctx, cancel: cancel, limit: max(1, limit)}
}

func (q *mailQueue) close() {
	q.mu.Lock()
	q.cancel()
	q.mu.Unlock()
	q.workers.Wait()
}

func (s *Server) queueMail(j *journal.Journal, job mailJob) {
	// Includes the wait behind the current batch and SMTP's own timeout.
	job.deadline = time.Now().Add(time.Minute)
	q := s.mailQueue
	q.mu.Lock()
	switch {
	case q.ctx.Err() != nil || len(q.waiting) == q.limit:
		q.mu.Unlock()
		s.settleDelivery(j, job, mail.DeliveryFailed)
		return
	case q.running == q.limit:
		q.waiting = append(q.waiting, job)
	default:
		q.running++
		q.workers.Go(func() {
			for more := true; more; job, more = q.next() {
				outcome := s.deliver(q.ctx, j, job)
				s.settleDelivery(j, job, outcome)
			}
		})
	}
	q.mu.Unlock()
}

func (q *mailQueue) next() (mailJob, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.waiting) == 0 {
		q.running--
		return mailJob{}, false
	}
	job := q.waiting[0]
	q.waiting[0] = mailJob{}
	q.waiting = q.waiting[1:]
	return job, true
}

func (s *Server) deliver(parent context.Context, j *journal.Journal, job mailJob) mail.DeliveryOutcome {
	ctx, cancel := context.WithDeadline(parent, job.deadline)
	defer cancel()
	if ctx.Err() != nil {
		return mail.DeliveryFailed
	}
	msg := mail.Message{To: job.to, Kind: mail.KindEmailChanged}
	if issued := job.issued; issued != nil {
		ok, err := j.AccountActions().CanDeliver(ctx, *issued, job.to, nowMS())
		if err != nil || !ok {
			return mail.DeliveryFailed
		}
		msg.Kind = mail.Kind(issued.Purpose)
		msg.Link, err = s.mail.Links.Link(issued.Purpose, issued.Token)
		if err != nil {
			return mail.DeliveryFailed
		}
	}
	if ctx.Err() != nil {
		return mail.DeliveryFailed
	}
	return mail.OutcomeOf(s.mail.Transport.Send(ctx, msg))
}

// An uncertain send may already be in the inbox. Restore earlier links
// only when we know the relay never accepted the replacement.
func (s *Server) settleDelivery(j *journal.Journal, job mailJob, outcome mail.DeliveryOutcome) {
	if job.issued == nil {
		if outcome != mail.DeliveryAccepted {
			s.logger.Printf("flip web: email change advisory delivery not confirmed")
		}
		return
	}
	action := job.issued.Action
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var err error
	switch outcome {
	case mail.DeliveryFailed:
		s.logger.Printf("flip web: %s link not sent", action.Purpose)
		err = j.AccountActions().WithdrawUndelivered(ctx, action, nowMS())
	case mail.DeliveryUncertain, mail.DeliveryAccepted:
		if outcome == mail.DeliveryUncertain {
			s.logger.Printf("flip web: %s delivery uncertain", action.Purpose)
		}
		err = j.AccountActions().MarkDelivered(ctx, action)
	}
	if err != nil {
		s.logger.Printf("flip web: could not record %s delivery", action.Purpose)
	}
}
