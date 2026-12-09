package main

import (
	"slices"
	"testing"
	"time"
)

func representativeForTest(accounts int) shape {
	s := representativeShape()
	s.Accounts = accounts
	return s
}

func countKinds(events []event, from, to time.Duration) map[kind]int {
	got := map[kind]int{}
	for _, e := range events {
		if e.At >= from && e.At < to {
			got[e.Kind]++
		}
	}
	return got
}

func TestPlanIsDeterministicAndOrdered(t *testing.T) {
	s := representativeForTest(25)
	a := plan(s, 0, 10*time.Minute)
	b := plan(s, 0, 10*time.Minute)
	if len(a) != len(b) {
		t.Fatalf("two plans of one shape differ in length: %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("event %d differs: %+v vs %+v", i, a[i], b[i])
		}
		if i > 0 && a[i].At < a[i-1].At {
			t.Fatalf("event %d at %v precedes event %d at %v", i, a[i].At, i-1, a[i-1].At)
		}
	}
}

func TestRepresentativeGivesEachAccountOneInteractionEveryThirtySecondsAcrossTheMix(t *testing.T) {
	s := representativeForTest(25)
	events := plan(s, 0, 10*time.Minute)
	perAccount := map[int]map[kind]int{}
	for _, e := range events {
		if e.Source != sourceInteraction {
			continue
		}
		if perAccount[e.Account] == nil {
			perAccount[e.Account] = map[kind]int{}
		}
		perAccount[e.Account][e.Kind]++
	}
	if len(perAccount) != 25 {
		t.Fatalf("%d Accounts interacted, want 25", len(perAccount))
	}
	for account, kinds := range perAccount {
		total := 0
		for _, k := range interactionMix {
			if kinds[k] == 0 {
				t.Errorf("Account %d never sent a %s interaction", account, k)
			}
			total += kinds[k]
		}
		if total != 20 {
			t.Errorf("Account %d sent %d interactions in 10 minutes, want one every 30 s (20)", account, total)
		}
	}
}

func TestRepresentativeSustainsTheRateWithStaggeredPolls(t *testing.T) {
	s := representativeForTest(25)
	events := plan(s, 0, 5*time.Minute)
	perSecond := map[time.Duration]int{}
	requestsAt := map[time.Duration]map[kind]int{}
	for _, e := range events {
		perSecond[e.At.Truncate(time.Second)]++
		if e.Kind != kindRecommend && e.Kind != kindLastBuy {
			continue
		}
		if requestsAt[e.At] == nil {
			requestsAt[e.At] = map[kind]int{}
		}
		requestsAt[e.At][e.Kind]++
		if requestsAt[e.At][e.Kind] > 2 {
			t.Fatalf("more than two %s requests planned at %v", e.Kind, e.At)
		}
	}
	for sec := time.Duration(0); sec < 5*time.Minute; sec += time.Second {
		if perSecond[sec] < s.RatePerSecond {
			t.Fatalf("second %v carries %d requests, want at least %d sustained", sec, perSecond[sec], s.RatePerSecond)
		}
	}
}

func TestRepresentativeQuotesBurstColdThenRefreshEachItemOncePerTTL(t *testing.T) {
	s := representativeForTest(3)
	events := plan(s, 0, 3*time.Minute)
	type key struct {
		account int
		item    int
	}
	times := map[key][]time.Duration{}
	firstAt := map[int]time.Duration{}
	for _, e := range events {
		if e.Source != sourceQuoteCache {
			continue
		}
		k := key{e.Account, e.Item}
		times[k] = append(times[k], e.At)
		if _, ok := firstAt[e.Account]; !ok {
			firstAt[e.Account] = e.At
		}
	}
	for account := 0; account < 3; account++ {
		cold := 0
		for _, e := range events {
			if e.Source == sourceQuoteCache && e.Account == account && e.At == firstAt[account] {
				cold++
			}
		}
		if cold != s.QuoteItems {
			t.Errorf("Account %d's cold burst holds %d Quotes, want %d at once", account, cold, s.QuoteItems)
		}
	}
	for k, at := range times {
		for i := 1; i < len(at); i++ {
			if gap := at[i] - at[i-1]; gap != s.QuoteTTL {
				t.Errorf("Account %d item %d refreshed after %v, want exactly the %v client TTL", k.account, k.item, gap, s.QuoteTTL)
			}
		}
	}
}

func TestColdQuoteBurstIsOmittedWhenTheClientCacheIsWarm(t *testing.T) {
	s := representativeForTest(2)
	s.ColdQuotes = false
	for _, e := range plan(s, 0, 30*time.Second) {
		if e.Source == sourceQuoteCache {
			t.Fatalf("a warm client sent %+v before its first TTL elapsed", e)
		}
	}
}

func TestQuoteRefreshKeepsItsTTLAcrossPhaseBoundaries(t *testing.T) {
	s := representativeForTest(2)
	before := plan(s, 0, 2*time.Minute)
	s.ColdQuotes = false
	after := plan(s, 2*time.Minute, 4*time.Minute)
	for account := 0; account < 2; account++ {
		var last, first time.Duration
		for _, e := range before {
			if e.Source == sourceQuoteCache && e.Account == account && e.Item == 0 {
				last = e.At
			}
		}
		for _, e := range after {
			if e.Source == sourceQuoteCache && e.Account == account && e.Item == 0 {
				first = e.At
				break
			}
		}
		if first-last != s.QuoteTTL {
			t.Errorf("Account %d refreshed across the phase after %s, want %s", account, first-last, s.QuoteTTL)
		}
	}
}

func TestBackgroundCadencesFollowThePlugin(t *testing.T) {
	s := representativeForTest(4)
	events := plan(s, 0, 20*time.Minute)
	counts := map[source]map[int]int{}
	for _, e := range events {
		if counts[e.Source] == nil {
			counts[e.Source] = map[int]int{}
		}
		counts[e.Source][e.Account]++
	}
	for account := 0; account < 4; account++ {
		if got := counts[sourceTaxConfig][account]; got != 20 {
			t.Errorf("Account %d polled tax config %d times in 20 minutes, want every minute", account, got)
		}
		if got := counts[sourceIdleRecommend][account]; got != 2 {
			t.Errorf("Account %d idle-polled Recommendations %d times in 20 minutes, want every ten", account, got)
		}
	}
}

func TestEvidenceUsesStaggeredAccountTimersWithJitter(t *testing.T) {
	s := representativeShape()
	const end = 20 * time.Minute
	evidence := func(from, to time.Duration) []event {
		var uploads []event
		for _, e := range plan(s, from, to) {
			if e.Kind == kindEvidence {
				uploads = append(uploads, e)
			}
		}
		return uploads
	}

	whole := evidence(0, end)
	byAccount := map[int][]time.Duration{}
	for i, e := range whole {
		if i > 0 && e.At == whole[i-1].At {
			t.Fatalf("Accounts %d and %d both upload evidence at %v", whole[i-1].Account, e.Account, e.At)
		}
		byAccount[e.Account] = append(byAccount[e.Account], e.At)
	}
	for account := 0; account < s.Accounts; account++ {
		times := byAccount[account]
		if len(times) < 3 || times[0] >= 5*time.Minute {
			t.Fatalf("Account %d uploads at %v, want a staggered start within five minutes and recurring uploads", account, times)
		}
		gaps := map[time.Duration]bool{}
		for i := 1; i < len(times); i++ {
			gap := times[i] - times[i-1]
			if gap < 5*time.Minute || gap > 5*time.Minute+30*time.Second {
				t.Errorf("Account %d uploads after %v, want 5m to 5m30s", account, gap)
			}
			gaps[gap] = true
		}
		if len(gaps) < 2 {
			t.Errorf("Account %d uses the same delay after each upload", account)
		}
	}
	const boundary = 7*time.Minute + 13*time.Second
	if split := append(evidence(0, boundary), evidence(boundary, end)...); !slices.Equal(whole, split) {
		t.Error("splitting the run into phases changed the evidence schedule")
	}
}

func TestResilienceSendsSixtyRecommendationsPerAccountPerMinuteBesideIntendedPluginTraffic(t *testing.T) {
	s := resilienceShape()
	s.Accounts = 25
	events := plan(s, 0, 5*time.Minute)
	abusive := map[int]int{}
	for _, e := range events {
		switch e.Source {
		case sourceAbusive:
			if e.Kind != kindRecommend {
				t.Fatalf("abusive traffic sent %s", e.Kind)
			}
			abusive[e.Account]++
		case sourceTopUp, sourceInteraction:
			t.Fatalf("resilience planned representative %s traffic", e.Source)
		}
	}
	for account := 0; account < 25; account++ {
		if abusive[account] != 300 {
			t.Errorf("Account %d sent %d abusive Recommendations in 5 minutes, want 60 per minute", account, abusive[account])
		}
		bursts := map[time.Duration]int{}
		for _, e := range events {
			if e.Account == account && e.Source == sourceAbusive {
				bursts[e.At]++
			}
		}
		if len(bursts) != 10 {
			t.Errorf("Account %d sent %d bursts, want two per minute", account, len(bursts))
		}
		for at, n := range bursts {
			if n != 30 {
				t.Errorf("Account %d sent %d at %s, want a 30-request burst", account, n, at)
			}
		}
	}
	got := countKinds(events, 0, 5*time.Minute)
	if got[kindQuote] == 0 || got[kindTaxConfig] == 0 {
		t.Errorf("resilience dropped intended Plugin traffic: %v", got)
	}
}

func TestPlanHonorsAnOffsetStart(t *testing.T) {
	s := representativeForTest(5)
	for _, e := range plan(s, 7*time.Minute, 9*time.Minute) {
		if e.At < 7*time.Minute || e.At >= 9*time.Minute {
			t.Fatalf("event %+v falls outside [7m, 9m)", e)
		}
	}
}
