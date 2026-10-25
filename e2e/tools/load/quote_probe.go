package main

// The probe runs after the measured traffic, using one Account's on-demand
// Quote allowance while another Account sends an intended Plugin Quote. Its
// own requests stay out of the latency and status samples for both profiles.

import (
	"fmt"
	"net/http"
	"strconv"
	"time"
)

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
	// A full bucket makes the 31st request an unambiguous burst boundary.
	time.Sleep(time.Duration(quoteBurst)*quoteRefill + time.Second)

	intendedDone := make(chan response, 1)
	go func() {
		r, _ := quote(intended)
		intendedDone <- r
	}()
	start := time.Now()
	for i := range quoteBurst + 1 {
		r, err := quote(probe)
		if err != nil {
			p.Err = fmt.Sprintf("burst Quote: %v", err)
			break
		}
		switch r.status {
		case http.StatusOK:
			p.BurstAccepted++
			if i == quoteBurst {
				p.Err = "the Quote after the burst was admitted"
			}
		case http.StatusTooManyRequests:
			p.BurstRefused++
			p.BurstRetryAfter = r.header.Get("Retry-After")
			if i < quoteBurst {
				p.Err = fmt.Sprintf("Quote %d within the burst was refused", i+1)
			}
		default:
			p.Err = fmt.Sprintf("burst Quote answered %d", r.status)
		}
	}
	p.BurstElapsed = time.Since(start)
	p.IntendedStatus = (<-intendedDone).status
	if p.Err != "" || p.BurstRefused != 1 {
		return p
	}
	after, err := strconv.Atoi(p.BurstRetryAfter)
	if err != nil || after < 1 {
		p.Err = fmt.Sprintf("burst refusal has Retry-After %q", p.BurstRetryAfter)
		return p
	}
	time.Sleep(time.Duration(after) * time.Second)
	r, err := quote(probe)
	if err != nil {
		p.Err = fmt.Sprintf("refilled Quote: %v", err)
		return p
	}
	p.RefillStatus = r.status
	r, err = quote(probe)
	if err != nil {
		p.Err = fmt.Sprintf("Quote after one refill: %v", err)
		return p
	}
	p.AfterRefillStatus = r.status
	return p
}
