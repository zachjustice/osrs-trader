package e2e

import "github.com/zachjustice/quality-flipping-algorithm/e2e/harness"

// marketFixtureNow is the capture time in testdata/wiki/meta.json.
const marketFixtureNow = 1787273002.0

// marketFixtureConfig admits a small set of candidates from the fixture.
func marketFixtureConfig() harness.Config {
	minProfit := int64(1000)
	minMargin := 0.0
	return harness.Config{MinProfitPerSlot: &minProfit, MinNetMargin: &minMargin}
}
