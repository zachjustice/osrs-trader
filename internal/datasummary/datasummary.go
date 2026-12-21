// Package datasummary reports how much market and journal data a strategy
// comparison would rest on, before any comparison runs. It changes nothing:
// market.db and the journal are both opened read-only by the caller.
//
// It adds no definition of its own for what counts as data. A five-minute
// timestamp is collected when any item has a row there (store.CoveredWindows,
// backtest.CoverageBasis), so a gap is a run of timestamps with no rows for
// any item. A side's row is usable when it has a price and at least one unit
// of volume (store.ItemSideAvailability). Exposures, Offer contexts and
// matched lots come from calibrate, the definitions calibrate-fill reports:
// repeated served polls of one Market snapshot are one Exposure, an Offer's
// semantics and tier are its earliest linked accepted Decision's, and lots are
// production matching under the Portfolio's overrides.
//
// Checksums identify completed, self-contained backups that callers keep stable
// throughout the report.
package datasummary

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/zachjustice/quality-flipping-algorithm/internal/backtest"
	"github.com/zachjustice/quality-flipping-algorithm/internal/calibrate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/grade"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/store"
)

// Sides are named as backtest names Holding marks: bid is the low price, ask
// the high.
const (
	SideBid = "bid"
	SideAsk = "ask"
)

// Input is one file the summary read and the SHA-256 of its bytes.
type Input struct {
	Role   string `json:"role"`
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// Checksums validates and hashes a self-contained SQLite backup.
func Checksums(role, path string) ([]Input, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("datasummary: inspect %s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("datasummary: %s is not a regular file", path)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("datasummary: resolve %s: %w", path, err)
	}
	for _, base := range []string{path, resolved} {
		for _, suffix := range []string{"-wal", "-journal"} {
			sidecar := base + suffix
			_, err := os.Lstat(sidecar)
			if err == nil {
				return nil, fmt.Errorf("datasummary: %s exists; create a self-contained SQLite backup of %s", sidecar, path)
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("datasummary: inspect %s: %w", sidecar, err)
			}
		}
	}

	input, err := checksum(role, path)
	if err != nil {
		return nil, err
	}
	return []Input{input}, nil
}

func checksum(role, path string) (Input, error) {
	f, err := os.Open(path)
	if err != nil {
		return Input{}, fmt.Errorf("datasummary: checksum %s: %w", path, err)
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return Input{}, fmt.Errorf("datasummary: checksum %s: %w", path, err)
	}
	return Input{Role: role, Path: path, Bytes: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}

// Gap is a run of consecutive uncollected timestamps, FromTS through ToTS
// inclusive.
type Gap struct {
	FromTS  int64 `json:"from_ts"`
	ToTS    int64 `json:"to_ts"`
	Missing int64 `json:"missing_timestamps"`
}

// ItemSide is how much of the covered period one item's side has usable
// data for. Share is Usable over the period's expected timestamps.
type ItemSide struct {
	ItemID int64   `json:"item_id"`
	Side   string  `json:"side"`
	Rows   int64   `json:"rows"`
	Usable int64   `json:"usable"`
	Share  float64 `json:"share"`
}

// Market is market.db's covered period, from its first to its last collected
// timestamp, the gaps inside it, and each item's per-side availability.
// FirstTS and LastTS are nil when nothing was collected.
type Market struct {
	Basis     string     `json:"basis"`
	FirstTS   *int64     `json:"first_ts"`
	LastTS    *int64     `json:"last_ts"`
	Expected  int64      `json:"expected_timestamps"`
	Collected int64      `json:"collected_timestamps"`
	Gaps      []Gap      `json:"gaps"`
	Items     []ItemSide `json:"items"`
}

// SummarizeMarket reads st's coverage and per-item availability.
func SummarizeMarket(st *store.Store) (Market, error) {
	m := Market{Basis: backtest.CoverageBasis, Gaps: []Gap{}, Items: []ItemSide{}}
	first, last, err := st.CoveredWindowBounds(0)
	if err != nil {
		return Market{}, err
	}
	if first == nil {
		return m, nil
	}
	m.FirstTS, m.LastTS = first, last
	m.Expected = (*last-*first)/store.BucketSeconds + 1
	missing, err := st.DerivedMissingWindows(*first, *last, 0)
	if err != nil {
		return Market{}, err
	}
	m.Collected = m.Expected - int64(len(missing))
	for _, ts := range missing {
		if n := len(m.Gaps); n > 0 && m.Gaps[n-1].ToTS+store.BucketSeconds == ts {
			m.Gaps[n-1].ToTS = ts
			m.Gaps[n-1].Missing++
			continue
		}
		m.Gaps = append(m.Gaps, Gap{FromTS: ts, ToTS: ts, Missing: 1})
	}
	rows, err := st.ItemSideAvailability()
	if err != nil {
		return Market{}, err
	}
	for _, r := range rows {
		m.Items = append(m.Items,
			ItemSide{ItemID: r.ItemID, Side: SideBid, Rows: r.Rows, Usable: r.BidUsable, Share: float64(r.BidUsable) / float64(m.Expected)},
			ItemSide{ItemID: r.ItemID, Side: SideAsk, Rows: r.Rows, Usable: r.AskUsable, Share: float64(r.AskUsable) / float64(m.Expected)})
	}
	return m, nil
}

// Context is a Recommendation's semantics and tier. Both are nil for an Offer
// or matched lot no accepted Decision links.
type Context struct {
	Semantics   *int64 `json:"semantics"`
	TierMinutes *int   `json:"tier_minutes"`
}

func linked(semantics int64, tierMinutes int) Context {
	return Context{Semantics: &semantics, TierMinutes: &tierMinutes}
}

func offerContext(c calibrate.RecommendationContext, ok bool) Context {
	if !ok || !c.Linked {
		return Context{}
	}
	return linked(c.Semantics, c.TierMinutes)
}

// ContextCount counts Quotes or Exposures in one context.
type ContextCount struct {
	Context
	Count int `json:"count"`
}

// DecisionCount counts Decisions with one action in one context.
type DecisionCount struct {
	Context
	Action string `json:"action"`
	Count  int    `json:"count"`
}

// OfferCount counts Offers of one origin in one context.
type OfferCount struct {
	Origin string `json:"origin"`
	Context
	Count int `json:"count"`
}

// LotCount counts matched lots by their buy and sell Offers' origins, in the
// buy Offer's context: the Decision that opened the flip.
type LotCount struct {
	BuyOrigin  string `json:"buy_origin"`
	SellOrigin string `json:"sell_origin"`
	Context
	Count int `json:"count"`
}

// Counts is a total and its split.
type Counts[T any] struct {
	Total int `json:"total"`
	Split []T `json:"split"`
}

// Journal is one Account's trading record summed over its Characters.
// Quotes are saved Suggestions, polling copies included; Offers exclude
// paired duplicates, as every Portfolio read does.
type Journal struct {
	UserID      string                `json:"user_id"`
	Characters  []string              `json:"characters"`
	Quotes      Counts[ContextCount]  `json:"quotes"`
	Exposures   Counts[ContextCount]  `json:"exposures"`
	Decisions   Counts[DecisionCount] `json:"decisions"`
	Offers      Counts[OfferCount]    `json:"offers"`
	MatchedLots Counts[LotCount]      `json:"matched_lots"`
}

type contextKey struct {
	linked    bool
	semantics int64
	tier      int
}

func keyOf(c Context) contextKey {
	if c.Semantics == nil {
		return contextKey{}
	}
	return contextKey{true, *c.Semantics, *c.TierMinutes}
}

// SummarizeJournal counts u's records in every one of its Characters, read
// through each Character's Portfolio.
func SummarizeJournal(ctx context.Context, u *journal.UserJournal) (Journal, error) {
	list, err := u.Characters().List(ctx, 0)
	if err != nil {
		return Journal{}, err
	}
	out := Journal{UserID: string(u.UserID()), Characters: []string{}}
	quotes, exposures := tally[contextKey, ContextCount]{}, tally[contextKey, ContextCount]{}
	decisions := tally[struct {
		contextKey
		action string
	}, DecisionCount]{}
	offers := tally[struct {
		contextKey
		origin string
	}, OfferCount]{}
	lots := tally[struct {
		contextKey
		buy, sell string
	}, LotCount]{}

	for _, c := range list.Characters {
		out.Characters = append(out.Characters, c.CharacterID)
		pf, err := u.CharacterPortfolio(ctx, c.CharacterID)
		if err != nil {
			return Journal{}, err
		}
		recs, err := pf.AllRecommendations()
		if err != nil {
			return Journal{}, fmt.Errorf("datasummary: load recommendations: %w", err)
		}
		sugs, err := pf.LoadSuggestions(nil, nil)
		if err != nil {
			return Journal{}, fmt.Errorf("datasummary: load suggestions: %w", err)
		}
		decs, err := pf.AllDecisions()
		if err != nil {
			return Journal{}, fmt.Errorf("datasummary: load decisions: %w", err)
		}
		all, err := pf.Offers().AllOffers()
		if err != nil {
			return Journal{}, fmt.Errorf("datasummary: load offers: %w", err)
		}
		overrides, err := pf.Overrides().AllOverrides()
		if err != nil {
			return Journal{}, fmt.Errorf("datasummary: load overrides: %w", err)
		}

		recByID := make(map[int64]journal.Recommendation, len(recs))
		for _, r := range recs {
			recByID[r.RecommendationID] = r
		}
		sugByKey := make(map[[2]int64]journal.Suggestion, len(sugs))
		// An Exposure belongs to one Character, so keys never span the loop.
		seen := map[calibrate.ExposureKey]bool{}
		for _, s := range sugs {
			sugByKey[[2]int64{s.RecommendationID, s.ItemID}] = s
			r, ok := recByID[s.RecommendationID]
			if !ok {
				continue
			}
			tier := grade.DecisionTierMinutes(r, &s)
			c := linked(r.Semantics, tier)
			quotes.add(keyOf(c), ContextCount{Context: c})
			e, _ := calibrate.ExposureOf(r, s.ItemID, tier)
			if !seen[e] {
				seen[e] = true
				exposures.add(keyOf(c), ContextCount{Context: c})
			}
		}
		for _, d := range decs {
			var c Context
			if r, ok := recByID[d.RecommendationID]; ok {
				var sug *journal.Suggestion
				if s, ok := sugByKey[[2]int64{d.RecommendationID, d.ItemID}]; ok {
					sug = &s
				}
				c = linked(r.Semantics, grade.DecisionTierMinutes(r, sug))
			}
			decisions.add(struct {
				contextKey
				action string
			}{keyOf(c), d.Action}, DecisionCount{Context: c, Action: d.Action})
		}

		contexts := calibrate.OfferContexts(decs, recs, sugs)
		origin := make(map[string]string, len(all))
		for _, o := range all {
			origin[o.UUID] = o.Origin
			oc, ok := contexts[o.UUID]
			c := offerContext(oc, ok)
			offers.add(struct {
				contextKey
				origin string
			}{keyOf(c), o.Origin}, OfferCount{Origin: o.Origin, Context: c})
		}
		for _, lot := range calibrate.MatchedLots(all, overrides) {
			oc, ok := contexts[lot.BuyUUID]
			c := offerContext(oc, ok)
			buy, sell := origin[lot.BuyUUID], origin[lot.SellUUID]
			lots.add(struct {
				contextKey
				buy, sell string
			}{keyOf(c), buy, sell}, LotCount{BuyOrigin: buy, SellOrigin: sell, Context: c})
		}
	}

	out.Quotes = quotes.counts(func(a, b ContextCount) bool { return contextLess(a.Context, b.Context) })
	out.Exposures = exposures.counts(func(a, b ContextCount) bool { return contextLess(a.Context, b.Context) })
	out.Decisions = decisions.counts(func(a, b DecisionCount) bool {
		if keyOf(a.Context) != keyOf(b.Context) {
			return contextLess(a.Context, b.Context)
		}
		return a.Action < b.Action
	})
	out.Offers = offers.counts(func(a, b OfferCount) bool {
		if a.Origin != b.Origin {
			return originRank(a.Origin) < originRank(b.Origin)
		}
		return contextLess(a.Context, b.Context)
	})
	out.MatchedLots = lots.counts(func(a, b LotCount) bool {
		if a.BuyOrigin != b.BuyOrigin {
			return originRank(a.BuyOrigin) < originRank(b.BuyOrigin)
		}
		if a.SellOrigin != b.SellOrigin {
			return originRank(a.SellOrigin) < originRank(b.SellOrigin)
		}
		return contextLess(a.Context, b.Context)
	})
	return out, nil
}

// tally counts rows by key, keeping the first row seen as each key's label.
type tally[K comparable, T interface{ withCount(int) T }] map[K]*struct {
	row T
	n   int
}

func (t tally[K, T]) add(k K, row T) {
	if e, ok := t[k]; ok {
		e.n++
		return
	}
	t[k] = &struct {
		row T
		n   int
	}{row, 1}
}

// counts returns the tally's rows, each with its count set, in less order.
func (t tally[K, T]) counts(less func(a, b T) bool) Counts[T] {
	out := Counts[T]{Split: make([]T, 0, len(t))}
	for _, e := range t {
		out.Total += e.n
		out.Split = append(out.Split, e.row.withCount(e.n))
	}
	sort.Slice(out.Split, func(i, j int) bool { return less(out.Split[i], out.Split[j]) })
	return out
}

func (c ContextCount) withCount(n int) ContextCount   { c.Count = n; return c }
func (c DecisionCount) withCount(n int) DecisionCount { c.Count = n; return c }
func (c OfferCount) withCount(n int) OfferCount       { c.Count = n; return c }
func (c LotCount) withCount(n int) LotCount           { c.Count = n; return c }

// contextLess orders linked contexts by semantics then tier, and unlinked
// last.
func contextLess(a, b Context) bool {
	ka, kb := keyOf(a), keyOf(b)
	if ka.linked != kb.linked {
		return ka.linked
	}
	if ka.semantics != kb.semantics {
		return ka.semantics < kb.semantics
	}
	return ka.tier < kb.tier
}

// originRank orders Offer origins as calibrate-fill's strata do.
func originRank(origin string) int {
	for i, o := range []string{"posted", "adopted", "imported"} {
		if o == origin {
			return i
		}
	}
	return 3
}
