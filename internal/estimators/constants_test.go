package estimators

import "testing"

type constantsFixture struct {
	BuyQueueShare  float64 `json:"BUY_QUEUE_SHARE"`
	SellQueueShare float64 `json:"SELL_QUEUE_SHARE"`
	ReplayFillRate float64 `json:"REPLAY_FILL_RATE"`
	WilsonZ        float64 `json:"WILSON_Z"`
	MADScale       float64 `json:"MAD_SCALE"`
}

func TestConstantsParity(t *testing.T) {
	var f constantsFixture
	loadFixture(t, "constants.json", &f)
	if BuyQueueShare != f.BuyQueueShare {
		t.Errorf("BuyQueueShare: got %v want %v", BuyQueueShare, f.BuyQueueShare)
	}
	if SellQueueShare != f.SellQueueShare {
		t.Errorf("SellQueueShare: got %v want %v", SellQueueShare, f.SellQueueShare)
	}
	if ReplayFillRate != f.ReplayFillRate {
		t.Errorf("ReplayFillRate: got %v want %v", ReplayFillRate, f.ReplayFillRate)
	}
	if WilsonZ != f.WilsonZ {
		t.Errorf("WilsonZ: got %v want %v", WilsonZ, f.WilsonZ)
	}
	if MADScale != f.MADScale {
		t.Errorf("MADScale: got %v want %v", MADScale, f.MADScale)
	}
}
