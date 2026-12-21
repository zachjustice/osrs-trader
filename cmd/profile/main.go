// Command profile is a single-item research card for the flip CLI
// (read-only). It turns a recent window of collected 5m data into a
// decision card: robust margin, volume, consistency, prefilter pass-rate,
// and the buy-limit-aware sustainable gp/hr per slot. Median statistics, so
// one spike cannot skew the card. Thresholds are imported from
// internal/evaluate, internal/estimators, internal/config, and
// internal/taxes rather than duplicated here, so this tool can never drift
// from the live strategy.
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
	"strconv"
	"strings"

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

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", a...)
	os.Exit(1)
}

func main() {
	dbPath := flag.String("db", "data/market.db", "market.db path")
	journalPath := flag.String("journal", "data/journal.db", "journal.db path")
	userID := flag.String("user", "", "account id whose shortlist history to read (required; see `flip accounts list`)")
	characterID := flag.String("character", "", "app identifier of the Character whose shortlist history to read (required when the Account has several)")
	mappingPath := flag.String("mapping", "", "path to a mapping JSON if not cached")
	cacheDir := flag.String("cache-dir", "", "wiki disk cache dir (default: config default)")
	days := flag.Float64("days", 7, "window, in days")
	flag.Parse()

	if flag.NArg() < 1 {
		fail("usage: profile [flags] <item name or id>")
	}
	item := flag.Arg(0)

	// One Character's shortlist history, never the shared journal's: "ever
	// recommended" is only meaningful about the operator asking. The account
	// is validated, not merely required -- an unchecked id would report this
	// item as never recommended, which is a research card's headline answer
	// delivered wrong rather than an error -- and journal.OpenPortfolio gives
	// an unconverted or too-new journal the same typed guidance every other
	// command does.
	//
	// It happens HERE, before the mapping fetch and the window scan, so a
	// mistyped id costs a sentence rather than the whole analysis.
	j, owner, err := journal.OpenPortfolio(*journalPath, "-user", *userID, "-character", *characterID)
	if err != nil {
		fail("%v", err)
	}
	defer j.Close()

	cfg := config.Default()
	if *cacheDir == "" {
		*cacheDir = cfg.CacheDir
	}

	mapping, err := loadMapping(*mappingPath, *cacheDir)
	if err != nil {
		fail("%v", err)
	}
	byID := make(map[int64]mappingItem, len(mapping))
	byName := make(map[string]mappingItem, len(mapping))
	for _, m := range mapping {
		byID[m.ID] = m
		byName[strings.ToLower(m.Name)] = m
	}
	var m mappingItem
	var ok bool
	if id, err := strconv.ParseInt(item, 10, 64); err == nil {
		m, ok = byID[id]
	} else {
		m, ok = byName[strings.ToLower(item)]
	}
	if !ok {
		fail("item not found: %q", item)
	}
	iid := m.ID
	var limit int64
	if m.Limit != nil {
		limit = *m.Limit
	}

	mkt, err := sql.Open("sqlite", *dbPath)
	if err != nil {
		fail("%v", err)
	}
	defer mkt.Close()

	var last sql.NullInt64
	if err := mkt.QueryRow("SELECT MAX(ts) FROM five_minute").Scan(&last); err != nil {
		fail("%v", err)
	}
	if !last.Valid {
		fail("market.db has no data — run `bin/flip collect` first.")
	}
	start := last.Int64 - int64(*days*86400)

	rows, err := mkt.Query(
		"SELECT ts,avg_high_price,avg_low_price,high_price_volume,low_price_volume "+
			"FROM five_minute WHERE ts>=? AND item_id=?", start, iid)
	if err != nil {
		fail("%v", err)
	}
	var both []obs
	for rows.Next() {
		var ts int64
		var hi, lo sql.NullFloat64
		var hv, lv sql.NullInt64
		if err := rows.Scan(&ts, &hi, &lo, &hv, &lv); err != nil {
			fail("%v", err)
		}
		if hi.Float64 != 0 && lo.Float64 > 0 {
			both = append(both, obs{ts: ts, hi: hi.Float64, lo: lo.Float64, vol: float64(hv.Int64 + lv.Int64)})
		}
	}
	rows.Close()
	if len(both) == 0 {
		fail("no two-sided data for %s in the last %gd", m.Name, *days)
	}

	nets := make([]float64, len(both))
	for i, o := range both {
		nets[i] = o.hi - o.lo - float64(taxes.GeTaxDefault(int(o.hi), int(iid)))
	}
	net := med(nets)

	los := make([]float64, len(both))
	for i, o := range both {
		los[i] = o.lo
	}
	loMed := med(los)

	vols := make([]float64, len(both))
	for i, o := range both {
		vols[i] = o.vol
	}
	volHr := med(vols) * 12

	pct := 0.0
	if loMed != 0 {
		pct = net / loMed
	}

	pos := 0
	for _, x := range nets {
		if x > 0 {
			pos++
		}
	}
	posFrac := float64(pos) / float64(len(nets))

	byDay := make(map[int64][]float64)
	for i, o := range both {
		byDay[o.ts/86400] = append(byDay[o.ts/86400], nets[i])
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

	// BuyQueueShare: compared against the buy limit below, a buy-side cap.
	volCap := estimators.BuyQueueShare * volHr * 4
	cap := volCap
	binds := "volume"
	if limit > 0 {
		binds = "volume"
		if float64(limit) <= volCap {
			binds = "buy limit"
		}
		cap = float64(limit)
		if cap > volCap {
			cap = volCap
		}
	}

	sugs, err := owner.LoadSuggestions(nil, nil)
	if err != nil {
		fail("%v", err)
	}
	recoCount := 0
	for _, s := range sugs {
		if s.ItemID == iid {
			recoCount++
		}
	}

	limitStr := "unknown"
	if limit > 0 {
		limitStr = strconv.FormatInt(limit, 10)
	}

	fmt.Printf("== %s (id %d) ==  last %gd, %d two-sided 5m windows\n", m.Name, iid, *days, len(both))
	fmt.Printf("  buy limit          %s\n", limitStr)
	fmt.Printf("  median buy price   %s\n", commaFloat(loMed))
	fmt.Printf("  net/unit (a/tax)   %s  (%.1f%% margin)\n", commaFloat(net), pct*100)
	fmt.Printf("  volume             %s/hr\n", commaFloat(volHr))
	fmt.Printf("  consistency        spread +ve %.0f%% of windows; %d/%d days +ve\n", posFrac*100, daysPos, len(byDay))
	fmt.Printf("  prefilter pass     %.0f%% of hours\n", passRate*100)
	fmt.Printf("  units per 4h cycle %s  (binds on: %s)\n", commaFloat(cap), binds)
	fmt.Printf("  sustainable gp/hr  %s per slot\n", commaFloat(cap*net/4))
	recoStr := "no"
	if recoCount > 0 {
		recoStr = "yes"
	}
	fmt.Printf("  ever recommended   %s\n", recoStr)
	fmt.Printf("\nNext: bin/flip explain %q -c config.yaml   (per-check audit + chosen q)\n", m.Name)
}

func commaFloat(v float64) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatFloat(v, 'f', 0, 64)
	var out []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, c)
	}
	if neg {
		return "-" + string(out)
	}
	return string(out)
}
