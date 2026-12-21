package panel_test

import (
	"bytes"
	"context"
	"encoding/gob"
	"fmt"
	"testing"

	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/experiment/panel"
)

// TestBuildPanel rebuilds the experiment panel from the operator's real
// databases and caches it. Every other driver reads that cache, so this
// runs once per pinned end_ts and the analyses that follow take seconds.
func TestBuildPanel(t *testing.T) {
	env, cfg := setup(t)

	ticks, err := panel.LoadTicks(cfg, testPortfolioOwner(env.UserID), 6, 8, cfg.HorizonHours+cfg.SellWindowHours, env.EndTS)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) == 0 {
		t.Fatal("no ticks matched")
	}
	t.Logf("ticks: %d  first=%d last=%d  (pinned end_ts=%d)",
		len(ticks), ticks[0].RunTS, ticks[len(ticks)-1].RunTS, env.EndTS)

	// The arm label goes in the log AND beside the gob. PanelPath is a
	// fixed OutDir/panel.gob every downstream driver reads blindly, so two
	// cells sharing one PANEL_OUT overwrite each other in silence; arm.txt
	// is how a stale panel is detectable at all. One output directory per
	// cell.
	t.Logf("arm: %s", env.ArmLabel())

	last := -1
	samples, err := panel.Build(context.Background(), cfg, ticks, env.EndTS, env.Build, func(done, total int) {
		if pct := done * 100 / total; pct/10 != last/10 {
			last = pct
			fmt.Printf("  build %d%% (%d/%d ticks)\n", pct, done, total)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Save(samples); err != nil {
		t.Fatal(err)
	}
	if err := env.Write("arm.txt", env.ArmLabel()+"\n"); err != nil {
		t.Fatal(err)
	}

	var labelled, buys, sells, rejected int
	for _, s := range samples {
		if s.Reject != "" {
			rejected++
		}
		if !s.Labelled {
			continue
		}
		labelled++
		if s.YBuy {
			buys++
		}
		if s.YSellOK && s.YSell {
			sells++
		}
	}
	t.Logf("samples=%d labelled=%d rejected_by_control=%d", len(samples), labelled, rejected)
	t.Logf("realized: P(buy)=%.3f  P(sell|buy)=%.3f",
		float64(buys)/float64(labelled), float64(sells)/float64(buys))
	t.Logf("wrote %s (arm %s)", env.PanelPath(), env.ArmLabel())
}

// TestBuildPanelSeamNoOp proves that the recency-half-life experiment is a
// SEAM and not a BEHAVIOUR: a panel built under that identity with the
// half-lives set explicitly to the cfg windows must be identical to one
// built with the zero value, which calls evaluate.Evaluate directly.
//
// Both panels are built in ONE process off ONE LoadTicks result, so nothing
// but the options value differs -- the market DB is live, and a second
// process could legitimately see different data.
//
// The comparison is on GOB BYTES, not reflect.DeepEqual: buildTick seeds
// TBuyH, HoldH, BuyFrac and SellFrac with math.NaN(), and DeepEqual(NaN,
// NaN) is false, so a DeepEqual here would fail on every unlabelled row of
// an identical panel. Gob is safe to compare byte-for-byte because Sample's
// transitive shape contains no map: it is scalars, strings, bools, *float64
// and one []float64 (estimators.FillLadder.Captured), all of which gob
// encodes in a fixed order.
func TestBuildPanelSeamNoOp(t *testing.T) {
	env, cfg := setup(t)

	ticks, err := panel.LoadTicks(cfg, testPortfolioOwner(env.UserID), 6, 8, cfg.HorizonHours+cfg.SellWindowHours, env.EndTS)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) == 0 {
		t.Fatal("no ticks matched")
	}

	ctl, err := panel.Build(context.Background(), cfg, ticks, env.EndTS, panel.BuildOptions{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	coupled, err := evaluate.NewExperiment("recency-half-life", map[string]float64{
		"buy_half_life_h": cfg.HorizonHours, "sell_half_life_h": cfg.SellWindowHours})
	if err != nil {
		t.Fatal(err)
	}
	seam, err := panel.Build(context.Background(), cfg, ticks, env.EndTS, panel.BuildOptions{Experiment: coupled}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(ctl) != len(seam) {
		t.Fatalf("sample count moved: control=%d seam=%d", len(ctl), len(seam))
	}
	if a, b := enc(t, ctl), enc(t, seam); !bytes.Equal(a, b) {
		for i := range ctl {
			if !bytes.Equal(enc(t, ctl[i]), enc(t, seam[i])) {
				t.Fatalf("panel moved at sample %d (run_ts=%d item=%d %q):\n control=%+v\n    seam=%+v",
					i, ctl[i].RunTS, ctl[i].ItemID, ctl[i].Name, ctl[i], seam[i])
			}
		}
		t.Fatalf("panel encodings differ (%d vs %d bytes) but no single sample does", len(a), len(b))
	}
	t.Logf("seam is a no-op over %d samples at %d ticks (pinned end_ts=%d)", len(ctl), len(ticks), env.EndTS)
}

// enc gob-encodes v with a fresh encoder, so every buffer carries its own
// type definitions and two buffers are directly comparable.
func enc(t *testing.T, v any) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(v); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
