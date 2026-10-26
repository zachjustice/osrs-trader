package main

// profile.go turns a traffic shape into a fixed list of timed requests. The
// plan is open-loop and a pure function of the shape, the window and the
// wall-clock phase, so two runs on the same hardware send the same traffic
// whatever the server's latency does to them.

import (
	"sort"
	"time"
)

type kind string

const (
	kindRecommend  kind = "recommendation"
	kindQuote      kind = "quote"
	kindLastBuy    kind = "last-buy"
	kindDecision   kind = "decision"
	kindSlotChange kind = "slot-change"
	kindTaxConfig  kind = "tax-config"
	kindEvidence   kind = "evidence"
	kindSlots      kind = "slots"
)

// source is why a request was planned, which decides which phase gates it
// counts toward and lets a test check one stream at a time.
type source string

const (
	sourceInteraction   source = "interaction"
	sourceQuoteCache    source = "quote-cache"
	sourceTaxConfig     source = "tax-config-poll"
	sourceEvidence      source = "evidence-delivery"
	sourceIdleRecommend source = "idle-recommendation-poll"
	sourceBurst         source = "burst"
	sourceTopUp         source = "top-up"
	sourceAbusive       source = "abusive-recommendation"
)

// interactionMix is what one person does in turn every InteractionEvery.
var interactionMix = []kind{kindRecommend, kindQuote, kindLastBuy, kindDecision, kindSlotChange}

// event is one planned request. Item indexes the Account's Quote pool; Seq
// numbers an Account's events of one source.
type event struct {
	At      time.Duration
	Account int
	Kind    kind
	Source  source
	Item    int
	Seq     int
}

// shape is one load profile. A zero duration or count switches its stream
// off.
type shape struct {
	Accounts int
	// InteractionEvery is how often each Account's active person acts.
	InteractionEvery time.Duration
	// RatePerSecond is the floor the plan tops every second up to.
	RatePerSecond int
	// BurstSize requests are sent at one instant every BurstEvery.
	BurstSize  int
	BurstEvery time.Duration
	// QuoteItems are the Plugin's on-screen items, each refreshed once per
	// QuoteTTL (PersonalQuotes.TTL_MS). ColdQuotes sends them all at once
	// first, as a Plugin with an empty cache does.
	QuoteItems int
	QuoteTTL   time.Duration
	ColdQuotes bool
	// The Plugin's background cadences: the tax-config poll, evidence
	// delivery on every UTC boundary, and the idle Recommendation poll
	// (FlipCopilotPlugin, EvidenceDelivery).
	TaxConfigEvery     time.Duration
	EvidenceEvery      time.Duration
	IdleRecommendEvery time.Duration
	// AbusiveRecommendEvery is each Account's resilience burst interval.
	// Each burst contains 30 requests, giving 60 per minute and spending
	// the documented burst-24 allowance.
	AbusiveRecommendEvery time.Duration
}

func pluginBackground(s shape) shape {
	s.QuoteItems = 8
	s.QuoteTTL = 60 * time.Second
	s.TaxConfigEvery = time.Minute
	s.EvidenceEvery = 5 * time.Minute
	s.IdleRecommendEvery = 10 * time.Minute
	return s
}

func representativeShape() shape {
	return pluginBackground(shape{
		Accounts:         25,
		InteractionEvery: 30 * time.Second,
		RatePerSecond:    10,
		BurstSize:        50,
		BurstEvery:       time.Minute,
		ColdQuotes:       true,
	})
}

// resilienceShape keeps the Plugin's intended traffic running beside the
// abusive stream, so the Quote quota is seen admitting it under pressure.
func resilienceShape() shape {
	return pluginBackground(shape{Accounts: 25, AbusiveRecommendEvery: 30 * time.Second})
}

// plan returns every request s sends in [from, to), ordered by time.
// wallPhase is the wall-clock time at offset zero, so evidence lands on real
// UTC boundaries; only its remainder modulo EvidenceEvery matters.
func plan(s shape, from, to time.Duration, wallPhase time.Duration) []event {
	var out []event
	add := func(e event) {
		if e.At >= from && e.At < to {
			out = append(out, e)
		}
	}
	// stagger spreads Accounts evenly over one period, so a periodic
	// stream is steady rather than synchronized.
	stagger := func(account int, period time.Duration) time.Duration {
		return period * time.Duration(account) / time.Duration(max(s.Accounts, 1))
	}
	periodic := func(account int, period time.Duration, src source, k kind) {
		if period <= 0 {
			return
		}
		for n, at := 0, from+stagger(account, period); at < to; n, at = n+1, at+period {
			add(event{At: at, Account: account, Kind: k, Source: src, Seq: n})
		}
	}
	for a := 0; a < s.Accounts; a++ {
		if s.InteractionEvery > 0 {
			for n, at := 0, from+stagger(a, s.InteractionEvery); at < to; n, at = n+1, at+s.InteractionEvery {
				k := interactionMix[(n+a)%len(interactionMix)]
				// An interaction Quote is a person opening an item beyond
				// the ones already on screen.
				add(event{At: at, Account: a, Kind: k, Source: sourceInteraction, Item: s.QuoteItems + n%max(s.QuoteItems, 1), Seq: n})
			}
		}
		if s.QuoteItems > 0 && s.QuoteTTL > 0 {
			start := stagger(a, s.QuoteTTL)
			if !s.ColdQuotes && from == 0 {
				start += s.QuoteTTL
			}
			for start < from {
				start += s.QuoteTTL
			}
			for n, at := 0, start; at < to; n, at = n+1, at+s.QuoteTTL {
				for item := 0; item < s.QuoteItems; item++ {
					add(event{At: at, Account: a, Kind: kindQuote, Source: sourceQuoteCache, Item: item, Seq: n})
				}
			}
		}
		periodic(a, s.TaxConfigEvery, sourceTaxConfig, kindTaxConfig)
		periodic(a, s.IdleRecommendEvery, sourceIdleRecommend, kindRecommend)
		if s.AbusiveRecommendEvery > 0 {
			for n, at := 0, from+stagger(a, s.AbusiveRecommendEvery); at < to; n, at = n+1, at+s.AbusiveRecommendEvery {
				for i := 0; i < 30; i++ {
					add(event{At: at, Account: a, Kind: kindRecommend, Source: sourceAbusive, Seq: n*30 + i})
				}
			}
		}
	}
	if s.EvidenceEvery > 0 {
		first := from + (s.EvidenceEvery-(wallPhase+from)%s.EvidenceEvery)%s.EvidenceEvery
		for n, at := 0, first; at < to; n, at = n+1, at+s.EvidenceEvery {
			for a := 0; a < s.Accounts; a++ {
				add(event{At: at, Account: a, Kind: kindEvidence, Source: sourceEvidence, Seq: n})
			}
		}
	}
	if s.BurstSize > 0 && s.BurstEvery > 0 && s.Accounts > 0 {
		for n, at := 0, from+s.BurstEvery/2; at < to; n, at = n+1, at+s.BurstEvery {
			for i := 0; i < s.BurstSize; i++ {
				// A synchronized refresh: every Account asks for advice and
				// re-reads its last buy at the same instant.
				k := kindRecommend
				if (i/s.Accounts)%2 == 1 {
					k = kindLastBuy
				}
				add(event{At: at, Account: i % s.Accounts, Kind: k, Source: sourceBurst, Seq: n})
			}
		}
	}
	if s.RatePerSecond > 0 && s.Accounts > 0 {
		perSecond := map[time.Duration]int{}
		for _, e := range out {
			if e.Source != sourceBurst {
				perSecond[e.At.Truncate(time.Second)]++
			}
		}
		next := 0
		for sec := from.Truncate(time.Second); sec < to; sec += time.Second {
			missing := s.RatePerSecond - perSecond[sec]
			for j := 0; j < missing; j++ {
				k := kindLastBuy
				if next%2 == 1 {
					k = kindSlots
				}
				add(event{At: sec + time.Second*time.Duration(j)/time.Duration(missing), Account: next % s.Accounts, Kind: k, Source: sourceTopUp, Seq: next})
				next++
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}
