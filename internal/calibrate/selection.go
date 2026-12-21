package calibrate

import (
	"fmt"
	"math"
	"slices"

	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
)

// Selection uses inclusive Unix seconds. Historical tiers and semantics
// need not be configured by today's model.
type Selection struct {
	StartTS     *int64 `json:"start_ts,omitempty"`
	EndTS       *int64 `json:"end_ts,omitempty"`
	Origin      string `json:"origin,omitempty"`
	TierMinutes int    `json:"tier_minutes,omitempty"`
	Semantics   int64  `json:"semantics,omitempty"`
}

func (s Selection) Validate() error {
	for _, ts := range []*int64{s.StartTS, s.EndTS} {
		if ts != nil && (*ts < 0 || *ts > math.MaxInt64/millisecondsPerSecond) {
			return fmt.Errorf("--start-ts and --end-ts require nonnegative Unix seconds in millisecond range")
		}
	}
	if s.StartTS != nil && s.EndTS != nil && *s.StartTS >= *s.EndTS {
		return fmt.Errorf("--start-ts must be earlier than --end-ts")
	}
	if s.Origin != "" && !slices.Contains(originOrder, s.Origin) {
		return fmt.Errorf("--origin must be posted, adopted or imported")
	}
	if s.TierMinutes < 0 || s.Semantics < 0 {
		return fmt.Errorf("--tier-minutes and --semantics must be positive")
	}
	return nil
}

// SelectionCounts partitions a leg before market coverage and outcomes.
// Each Offer counts once, at the first failed filter.
type SelectionCounts struct {
	Included       int `json:"included"`
	OtherOrigin    int `json:"other_origin"`
	MissingTime    int `json:"missing_posted_at"`
	BeforeStart    int `json:"before_start_ts"`
	AfterEnd       int `json:"window_exceeds_end_ts"`
	MissingLink    int `json:"missing_link"`
	OtherTier      int `json:"other_tier"`
	OtherSemantics int `json:"other_semantics"`
}

func (s Selection) include(o journal.Offer, h int64, c RecommendationContext, counts *SelectionCounts) bool {
	switch {
	case s.Origin != "" && o.Origin != s.Origin:
		counts.OtherOrigin++
	case (s.StartTS != nil || s.EndTS != nil) && o.PostedAtMs == nil:
		counts.MissingTime++
	case s.StartTS != nil && *o.PostedAtMs < *s.StartTS*millisecondsPerSecond:
		counts.BeforeStart++
	// Compare the full deadline before trimming partial market buckets.
	case s.EndTS != nil && *o.PostedAtMs > *s.EndTS*millisecondsPerSecond-h:
		counts.AfterEnd++
	case (s.TierMinutes != 0 || s.Semantics != 0) && !c.Linked:
		counts.MissingLink++
	case s.TierMinutes != 0 && c.TierMinutes != s.TierMinutes:
		counts.OtherTier++
	case s.Semantics != 0 && c.Semantics != s.Semantics:
		counts.OtherSemantics++
	default:
		counts.Included++
		return true
	}
	return false
}
