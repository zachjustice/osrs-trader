package panel_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

// TestBuildPanel rebuilds the experiment panel from the operator's real
// databases and caches it. Every other driver reads that cache, so this
// runs once per pinned end_ts and the analyses that follow take seconds.
func TestBuildPanel(t *testing.T) {
	env, cfg := setup(t)

	ticks, err := panel.LoadTicks(cfg, 6, 8, cfg.HorizonHours+cfg.SellWindowHours, env.EndTS)
	if err != nil {
		t.Fatal(err)
	}
	if len(ticks) == 0 {
		t.Fatal("no ticks matched")
	}
	t.Logf("ticks: %d  first=%d last=%d  (pinned end_ts=%d)",
		len(ticks), ticks[0].RunTS, ticks[len(ticks)-1].RunTS, env.EndTS)

	last := -1
	samples, err := panel.Build(context.Background(), cfg, ticks, env.EndTS, func(done, total int) {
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
	t.Logf("wrote %s", env.PanelPath())
}
