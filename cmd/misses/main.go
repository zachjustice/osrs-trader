// Command misses is a retrospective strategic-miss finder for the flip CLI
// (read-only). It ranks consistent, liquid, profitable items that the
// algorithm never recommended, and attributes each to the prefilter gate
// that drops it. Uses median statistics so a single price spike cannot
// create a miss. Thresholds are imported from internal/evaluate,
// internal/estimators, internal/config, and internal/taxes rather than
// duplicated here, so this tool can never drift from the live strategy.
package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"

	_ "modernc.org/sqlite"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/estimators"
	"github.com/zachjustice/quality-flipping-algorithm/internal/evaluate"
	"github.com/zachjustice/quality-flipping-algorithm/internal/journal"
	"github.com/zachjustice/quality-flipping-algorithm/internal/taxes"
)

const mapURL = "https://prices.runescape.wiki/api/v1/osrs/mapping"

type mappingItem struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Limit *int64 `json:"limit"`
}

func loadMapping(path, cacheDir string) ([]mappingItem, error) {
	if path != "" {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var m []mappingItem
		return m, json.Unmarshal(b, &m)
	}
	sum := sha256.Sum256([]byte(mapURL))
	p := cacheDir + "/" + hex.EncodeToString(sum[:])[:24] + ".json"
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("mapping not cached at %s. Pass --mapping PATH, or run `bin/flip explain <item>` once", p)
	}
	var m []mappingItem
	return m, json.Unmarshal(b, &m)
}

func med(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// passesPrefilter is the Prefilter's own per-hour gate, margin floor
// included, applied to one hour's median prices.
func passesPrefilter(hi, lo, vol, minNetMargin float64) bool {
	return evaluate.MeasureHour(&hi, &lo, vol).Passes(minNetMargin)
}

type obs struct {
	ts     int64
	hi, lo float64
	vol    float64
}

type result struct {
	name          string
	limit         int64
	net, volHr    float64
	pct, pos      float64
	daysPos, days int
	passRate      float64
	gpHr          float64
	reco          bool
}

func main() {
	dbPath := flag.String("db", "data/market.db", "market.db path")
	journalPath := flag.String("journal", "data/journal.db", "journal.db path")
	userID := flag.String("user", "", "account id whose shortlist history to compare against (required; see `flip accounts list`)")
	characterID := flag.String("character", "", "app identifier of the Character whose shortlist history to read (required when the Account has several)")
	mappingPath := flag.String("mapping", "", "path to a mapping JSON if not cached")
	cacheDir := flag.String("cache-dir", "", "wiki disk cache dir (default: config default)")
	days := flag.Float64("days", 7, "window, in days")
	top := flag.Int("top", 30, "rows to print")
	flag.Parse()

	// "Was this item ever recommended?" is a question about ONE Character's
	// shortlist history: journal.db is shared, and an answer pooled across
	// Portfolios would call an item recommended because somebody else saw it.
	//
	// The account is validated, not merely required. An unchecked id is the
	// worst input this tool can take: every item comes back never-recommended,
	// so the output is a full page of confident misses rather than an error.
	// Going through journal.OpenPortfolio also turns an unconverted or too-new
	// journal into the typed guidance every other command gives, instead of
	// a bare "no such column: user_id" -- and doing it HERE, before the
	// mapping fetch and the window scan, costs a mistyped id a sentence
	// rather than the whole analysis.
	j, owner, err := journal.OpenPortfolio(*journalPath, "-user", *userID, "-character", *characterID)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer j.Close()

	cfg := config.Default()
	if *cacheDir == "" {
		*cacheDir = cfg.CacheDir
	}

	mapping, err := loadMapping(*mappingPath, *cacheDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	meta := make(map[int64]mappingItem, len(mapping))
	for _, m := range mapping {
		meta[m.ID] = m
	}

	mkt, err := sql.Open("sqlite", *dbPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer mkt.Close()

	var last sql.NullInt64
	if err := mkt.QueryRow("SELECT MAX(ts) FROM five_minute").Scan(&last); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if !last.Valid {
		fmt.Fprintln(os.Stderr, "market.db has no data — run `bin/flip collect` first.")
		os.Exit(1)
	}
	start := last.Int64 - int64(*days*86400)

	var nTS int
	if err := mkt.QueryRow("SELECT COUNT(DISTINCT ts) FROM five_minute WHERE ts>=?", start).Scan(&nTS); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	rows, err := mkt.Query(
		"SELECT ts,item_id,avg_high_price,avg_low_price,high_price_volume,low_price_volume "+
			"FROM five_minute WHERE ts>=?", start)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	per := make(map[int64][]obs)
	for rows.Next() {
		var ts, iid int64
		var hi, lo sql.NullFloat64
		var hv, lv sql.NullInt64
		if err := rows.Scan(&ts, &iid, &hi, &lo, &hv, &lv); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		per[iid] = append(per[iid], obs{
			ts:  ts,
			hi:  hi.Float64,
			lo:  lo.Float64,
			vol: float64(hv.Int64 + lv.Int64),
		})
	}
	rows.Close()

	sugs, err := owner.LoadSuggestions(nil, nil)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	recs := make(map[int64]bool, len(sugs))
	for _, s := range sugs {
		recs[s.ItemID] = true
	}

	minDays := int(*days) - 1
	if minDays < 2 {
		minDays = 2
	}

	var res []result
	for iid, allObs := range per {
		m, ok := meta[iid]
		if !ok {
			continue
		}
		var both []obs
		for _, o := range allObs {
			if o.hi != 0 && o.lo > 0 {
				both = append(both, o)
			}
		}
		if len(both) < 48 { // need ~4h of two-sided data over the window
			continue
		}

		nets := make([]float64, len(both))
		pcts := make([]float64, len(both))
		for i, o := range both {
			nets[i] = o.hi - o.lo - float64(taxes.GeTaxDefault(int(o.hi), int(iid)))
			pcts[i] = (o.hi - o.lo - float64(taxes.GeTaxDefault(int(o.hi), int(iid)))) / o.lo
		}
		net := med(nets)
		vols := make([]float64, len(both))
		for i, o := range both {
			vols[i] = o.vol
		}
		volHr := med(vols) * 12

		pos := 0
		for _, x := range nets {
			if x > 0 {
				pos++
			}
		}
		posFrac := float64(pos) / float64(len(nets))

		byDay := make(map[int64][]float64)
		for _, o := range both {
			d := o.ts / 86400
			byDay[d] = append(byDay[d], o.hi-o.lo-float64(taxes.GeTaxDefault(int(o.hi), int(iid))))
		}
		daysPos := 0
		for _, v := range byDay {
			if med(v) > 0 {
				daysPos++
			}
		}

		byHour := make(map[int64][]obs)
		for _, o := range both {
			h := o.ts / 3600
			byHour[h] = append(byHour[h], o)
		}
		passCount := 0
		for _, cs := range byHour {
			his := make([]float64, len(cs))
			los := make([]float64, len(cs))
			var vol float64
			for i, c := range cs {
				his[i] = c.hi
				los[i] = c.lo
				vol += c.vol
			}
			if passesPrefilter(med(his), med(los), vol, cfg.MinNetMargin) {
				passCount++
			}
		}
		passRate := 0.0
		if len(byHour) > 0 {
			passRate = float64(passCount) / float64(len(byHour))
		}

		var limit int64 = evaluate.DefaultBuyLimit
		if m.Limit != nil && *m.Limit > 0 {
			limit = *m.Limit
		}
		cap := float64(limit)
		// BuyQueueShare: this caps acquirable units against the buy limit
		// (a 4h window), a buy-side quantity.
		if volCap := estimators.BuyQueueShare * volHr * 4; volCap < cap {
			cap = volCap
		}

		res = append(res, result{
			name: m.Name, limit: limit, net: net, volHr: volHr, pct: med(pcts),
			pos: posFrac, daysPos: daysPos, days: len(byDay), passRate: passRate,
			gpHr: cap * net / 4, reco: recs[iid],
		})
	}

	consistent := func(r result) bool {
		return r.pos >= 0.80 && r.volHr >= 8 && r.net > 0 &&
			r.days >= minDays && r.daysPos == r.days && r.passRate >= 0.5
	}
	gate := func(r result) string {
		if r.volHr < evaluate.MinHourlyVolume {
			return "vol < 5/hr"
		}
		if r.volHr*r.net < evaluate.MinHourlyEdgeGP {
			return "edge-flow < 25k"
		}
		if r.pct < cfg.MinNetMargin {
			return "margin < 1%"
		}
		return "passes prefilter (lost to min_profit / 200-cap / 1h-noise)"
	}

	var miss []result
	for _, r := range res {
		if consistent(r) && !r.reco {
			miss = append(miss, r)
		}
	}
	sort.Slice(miss, func(i, j int) bool { return miss[i].gpHr > miss[j].gpHr })

	fmt.Printf("window: last %gd (%d 5m windows)  items analyzed: %d  consistent misses: %d\n\n",
		*days, nTS, len(res), len(miss))
	fmt.Printf("%-30s%7s%8s%6s%8s%6s%9s  why not recommended\n",
		"item", "lim", "net", "mgn%", "vol/h", "pass%", "gp/hr")
	for i, r := range miss {
		if i >= *top {
			break
		}
		name := r.name
		if len(name) > 29 {
			name = name[:29]
		}
		fmt.Printf("%-30s%7d%8.0f%5.1f%%%8.0f%5.0f%%%9.0f  %s\n",
			name, r.limit, r.net, r.pct*100, r.volHr, r.passRate*100, r.gpHr, gate(r))
	}
	fmt.Println("\nattribution (all consistent misses):")
	counts := make(map[string]int)
	var order []string
	for _, r := range miss {
		g := gate(r)
		if counts[g] == 0 {
			order = append(order, g)
		}
		counts[g]++
	}
	sort.Slice(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
	for _, g := range order {
		fmt.Printf("  %3d  %s\n", counts[g], g)
	}
}
