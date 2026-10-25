package main

// The probe runs after the measured traffic, using one Account's on-demand
// Quote allowance while another Account sends an intended Plugin Quote. Its
// own requests stay out of the latency and status samples for both profiles.
//
// It sends sequentially and records what was admitted before each refusal
// and when, so evaluate judges admissions against the elapsed time rather
// than against fixed statuses that depend on how fast the harness sends.

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// quoteRefillWindow is long enough for the refill rate to be told apart from
// a slower one within a tolerance of one admission.
const quoteRefillWindow = 10 * time.Second

func runQuoteProbe(accounts []*account, onDemandPool bool) *quoteProbe {
	p := &quoteProbe{}
	if len(accounts) < 2 || !onDemandPool {
		p.Err = "the Quote probe needs two Accounts and an item outside the Market Snapshot"
		return p
	}
	probe, intended := accounts[0], accounts[1]
	quote := func(a *account) (response, error) {
		req, _, err := a.request(event{Kind: kindQuote, Item: 0})
		if err != nil {
			return response{}, err
		}
		return a.do(a.plugin, req)
	}
	warmed, err := quote(probe)
	if err != nil || warmed.status != http.StatusOK {
		p.Err = fmt.Sprintf("warm on-demand Quote: status %d, error %v", warmed.status, err)
		return p
	}
	// The burst starts from a full bucket.
	time.Sleep(time.Duration(quoteBurst)*quoteRefill + time.Second)

	intendedDone := make(chan response, 1)
	go func() {
		r, _ := quote(intended)
		intendedDone <- r
	}()
	start := time.Now()
	// untilRefused counts admissions up to the next refusal and returns that
	// refusal, bounded so an unenforced limit still ends.
	untilRefused := func(stage string) (admitted int, refusedAt time.Duration, refusal response, ok bool) {
		for range 3 * quoteBurst {
			r, err := quote(probe)
			if err != nil {
				p.Err = fmt.Sprintf("%s Quote: %v", stage, err)
				return admitted, 0, r, false
			}
			switch r.status {
			case http.StatusOK:
				admitted++
			case http.StatusTooManyRequests:
				return admitted, time.Since(start), r, true
			default:
				p.Err = fmt.Sprintf("%s Quote answered %d", stage, r.status)
				return admitted, 0, r, false
			}
		}
		p.Err = fmt.Sprintf("%s: no refusal after %d Quotes", stage, admitted)
		return admitted, 0, response{}, false
	}
	var refusal response
	var ok bool
	p.BurstAdmitted, p.BurstRefusedAt, refusal, ok = untilRefused("burst")
	p.IntendedStatus = (<-intendedDone).status
	if !ok {
		return p
	}
	p.RetryAfter = refusal.header.Get("Retry-After")
	if after, err := strconv.Atoi(p.RetryAfter); err != nil || after < 1 {
		p.Err = fmt.Sprintf("burst refusal has Retry-After %q", p.RetryAfter)
		return p
	}
	time.Sleep(quoteRefillWindow)
	p.RefillAdmitted, p.RefillRefusedAt, _, _ = untilRefused("refill")
	return p
}
