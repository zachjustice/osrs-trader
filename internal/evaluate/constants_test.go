package evaluate

import "testing"

// constantsFixture mirrors every module constant in constants.go. This is
// the cheapest test in the suite and the one that guards the six TRAP
// values (constants.go's doc comment) from a silent copy-paste regression:
// each of those six was deliberately frozen at a value that a reimplementer
// copying from config.Default() would get wrong.
type constantsFixture struct {
	LookbackHours            float64   `json:"LOOKBACK_HOURS"`
	QGrid                    []float64 `json:"Q_GRID"`
	SpreadAlphas             []float64 `json:"SPREAD_ALPHAS"`
	LevelHalfLifeH           float64   `json:"LEVEL_HALF_LIFE_H"`
	VolumeHalfLifeH          float64   `json:"VOLUME_HALF_LIFE_H"`
	VolumeQuantile           float64   `json:"VOLUME_QUANTILE"`
	SizeSearchRatio          float64   `json:"SIZE_SEARCH_RATIO"`
	SizeSearchMinGain        float64   `json:"SIZE_SEARCH_MIN_GAIN"`
	SizeSearchOvershoot      float64   `json:"SIZE_SEARCH_OVERSHOOT"`
	OUSparseMinMids          int       `json:"OU_SPARSE_MIN_MIDS"`
	MinHourlyVolume          float64   `json:"MIN_HOURLY_VOLUME"`
	MinHourlyEdgeGP          float64   `json:"MIN_HOURLY_EDGE_GP"`
	MaxPrefilterItems        int       `json:"MAX_PREFILTER_ITEMS"`
	PrefilterWindowHours     float64   `json:"PREFILTER_WINDOW_HOURS"`
	PrefilterPassFraction    float64   `json:"PREFILTER_PASS_FRACTION"`
	PrefilterMinHistoryHours int       `json:"PREFILTER_MIN_HISTORY_HOURS"`
	PrefilterBidQuantile     float64   `json:"PREFILTER_BID_QUANTILE"`
	DefaultBuyLimit          int       `json:"DEFAULT_BUY_LIMIT"`
	MinCoverage              float64   `json:"MIN_COVERAGE"`
	MaxStalenessMin          float64   `json:"MAX_STALENESS_MIN"`
	MaxBucketVolumeFrac      float64   `json:"MAX_BUCKET_VOLUME_FRAC"`
	DriftGuardFrac           float64   `json:"DRIFT_GUARD_FRAC"`
	DriftWindowHours         float64   `json:"DRIFT_WINDOW_HOURS"`
	MinFillableFlow          float64   `json:"MIN_FILLABLE_FLOW"`
	LongSellWindowH          float64   `json:"LONG_SELL_WINDOW_H"`
	RTMinConditioning        int       `json:"RT_MIN_CONDITIONING"`
	Bucket5mHours            float64   `json:"BUCKET_5M_HOURS"`
	Bucket5mSeconds          int       `json:"BUCKET_5M_SECONDS"`
	StuckMarkoutFrac         float64   `json:"STUCK_MARKOUT_FRAC"`
	PartialMarkoutFrac       float64   `json:"PARTIAL_MARKOUT_FRAC"`
}

func TestConstantsPinned(t *testing.T) {
	var want constantsFixture
	loadFixture(t, "constants.json", &want)

	assertAlmostEqual(t, "LookbackHours", LookbackHours, want.LookbackHours, epsArith)
	assertAlmostEqual(t, "LevelHalfLifeH (TRAP)", LevelHalfLifeH, want.LevelHalfLifeH, epsArith)
	assertAlmostEqual(t, "VolumeHalfLifeH", VolumeHalfLifeH, want.VolumeHalfLifeH, epsArith)
	assertAlmostEqual(t, "VolumeQuantile", VolumeQuantile, want.VolumeQuantile, epsArith)
	assertAlmostEqual(t, "SizeSearchRatio", SizeSearchRatio, want.SizeSearchRatio, epsArith)
	assertAlmostEqual(t, "SizeSearchMinGain", SizeSearchMinGain, want.SizeSearchMinGain, epsArith)
	assertAlmostEqual(t, "SizeSearchOvershoot", SizeSearchOvershoot, want.SizeSearchOvershoot, epsArith)
	if OUSparseMinMids != want.OUSparseMinMids {
		t.Errorf("OUSparseMinMids: got %d want %d", OUSparseMinMids, want.OUSparseMinMids)
	}
	assertAlmostEqual(t, "MinHourlyVolume", MinHourlyVolume, want.MinHourlyVolume, epsArith)
	assertAlmostEqual(t, "MinHourlyEdgeGP (TRAP)", MinHourlyEdgeGP, want.MinHourlyEdgeGP, epsArith)
	if MaxPrefilterItems != want.MaxPrefilterItems {
		t.Errorf("MaxPrefilterItems: got %d want %d", MaxPrefilterItems, want.MaxPrefilterItems)
	}
	assertAlmostEqual(t, "PrefilterWindowHours", PrefilterWindowHours, want.PrefilterWindowHours, epsArith)
	assertAlmostEqual(t, "PrefilterPassFraction", PrefilterPassFraction, want.PrefilterPassFraction, epsArith)
	if PrefilterMinHistoryHours != want.PrefilterMinHistoryHours {
		t.Errorf("PrefilterMinHistoryHours: got %d want %d", PrefilterMinHistoryHours, want.PrefilterMinHistoryHours)
	}
	assertAlmostEqual(t, "PrefilterBidQuantile", PrefilterBidQuantile, want.PrefilterBidQuantile, epsArith)
	if DefaultBuyLimit != want.DefaultBuyLimit {
		t.Errorf("DefaultBuyLimit: got %d want %d", DefaultBuyLimit, want.DefaultBuyLimit)
	}
	assertAlmostEqual(t, "MinCoverage (TRAP)", MinCoverage, want.MinCoverage, epsArith)
	assertAlmostEqual(t, "MaxStalenessMin (TRAP)", MaxStalenessMin, want.MaxStalenessMin, epsArith)
	assertAlmostEqual(t, "MaxBucketVolumeFrac", MaxBucketVolumeFrac, want.MaxBucketVolumeFrac, epsArith)
	assertAlmostEqual(t, "DriftGuardFrac", DriftGuardFrac, want.DriftGuardFrac, epsArith)
	assertAlmostEqual(t, "DriftWindowHours (TRAP)", DriftWindowHours, want.DriftWindowHours, epsArith)
	assertAlmostEqual(t, "MinFillableFlow", MinFillableFlow, want.MinFillableFlow, epsArith)
	assertAlmostEqual(t, "LongSellWindowH", LongSellWindowH, want.LongSellWindowH, epsArith)
	if RTMinConditioning != want.RTMinConditioning {
		t.Errorf("RTMinConditioning: got %d want %d", RTMinConditioning, want.RTMinConditioning)
	}
	assertAlmostEqual(t, "Bucket5mHours", Bucket5mHours, want.Bucket5mHours, epsArith)
	if Bucket5mSeconds != want.Bucket5mSeconds {
		t.Errorf("Bucket5mSeconds: got %d want %d", Bucket5mSeconds, want.Bucket5mSeconds)
	}

	assertAlmostEqual(t, "StuckMarkoutFrac", StuckMarkoutFrac, want.StuckMarkoutFrac, epsArith)
	assertAlmostEqual(t, "PartialMarkoutFrac", PartialMarkoutFrac, want.PartialMarkoutFrac, epsArith)

	if len(QGrid) != len(want.QGrid) {
		t.Fatalf("QGrid length: got %d want %d", len(QGrid), len(want.QGrid))
	}
	for i := range QGrid {
		assertAlmostEqual(t, "QGrid[%d]", QGrid[i], want.QGrid[i], epsArith)
	}

	// SpreadAlphas is pinned for exactly the reason QGrid is: it decides
	// which prices get scored at all, so a silent drift in it would quietly
	// reshape every ranking. See its doc comment for the measurement.
	if len(SpreadAlphas) != len(want.SpreadAlphas) {
		t.Fatalf("SpreadAlphas length: got %d want %d", len(SpreadAlphas), len(want.SpreadAlphas))
	}
	for i := range SpreadAlphas {
		assertAlmostEqual(t, "SpreadAlphas[%d]", SpreadAlphas[i], want.SpreadAlphas[i], epsArith)
	}
}
