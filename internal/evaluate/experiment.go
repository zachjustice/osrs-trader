package evaluate

import (
	"fmt"
	"maps"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
	"github.com/zachjustice/quality-flipping-algorithm/internal/series"
)

// Experiment is a research variant's identity: a registered name plus every
// parameter that variant declares. It is the only way to run Evaluate under
// anything other than the shipped control, so a replay, an explain and a
// panel cell can each say exactly which variant produced their numbers, and
// a later comparison can pin that identity as an input.
//
// The ZERO VALUE IS THE CONTROL, and EvaluateExperiment runs Evaluate itself
// for it rather than an equivalent reconstruction. Fields are unexported so
// an Experiment exists only through NewExperiment or ParseExperiment, which
// reject unknown names, missing or unknown parameters and non-finite values.
//
// Production paths (the market scorer, flip web, live Recommendation
// construction) call Evaluate or EvaluateGlobal, which take no Experiment;
// TestOnlyResearchCallersNameExperiments keeps it that way.
type Experiment struct {
	name   string
	params map[string]float64
}

// ExperimentIdentity is an Experiment's reportable form, recorded in
// `flip explain --json` and `flip backtest --json` whenever a variant ran.
// Params is never nil, so a variant without parameters reports `{}`.
type ExperimentIdentity struct {
	Name   string             `json:"name"`
	Params map[string]float64 `json:"params"`
}

type experimentParam struct {
	name, doc string
}

// experimentDef is one registered variant. Every declared parameter is
// required: a variant whose parameters could silently default would let two
// identically named arms measure different things.
type experimentDef struct {
	name, summary string
	params        []experimentParam
	apply         func(o *evalOpts, p map[string]float64)
	// windows, when set, pins the buy and sell windows the variant prices
	// at in place of the tier's (Experiment.PinWindows). Its parameters must
	// be positive: a zero window floors to one bucket and still prices.
	windows func(p map[string]float64) (buyH, sellH float64)
	// rerankLive replaces live allocation's walk as well as changing
	// evaluation; see AllocatePersonalExperiment.
	rerankLive bool
}

// experiments is the registry, in the order valid experiments are listed.
var experiments = []experimentDef{
	{
		name: "recency-half-life",
		summary: "weight each leg's fill history by its own recency half-life instead of its window; " +
			"the windows stay cfg's horizon and sell window, and a half-life <= 0 means no recency weighting",
		params: []experimentParam{
			{"buy_half_life_h", "buy leg's recency half-life, hours"},
			{"sell_half_life_h", "sell leg's recency half-life, hours"},
		},
		apply: func(o *evalOpts, p map[string]float64) {
			o.buyWin.HalfLifeH = p["buy_half_life_h"]
			o.sellWin.HalfLifeH = p["sell_half_life_h"]
		},
	},
	{
		name: "pinned-windows",
		summary: "price under explicitly pinned buy and sell windows instead of the tier's equal split; the " +
			"half_life check, drift's per-horizon scale and a replay's Offer deadlines read the pinned windows, " +
			"and each leg's recency half-life stays coupled to its window",
		params: []experimentParam{
			{"buy_window_h", "buy window, hours (> 0)"},
			{"sell_window_h", "sell window, hours (> 0)"},
		},
		windows: func(p map[string]float64) (float64, float64) { return p["buy_window_h"], p["sell_window_h"] },
	},
	{
		name:    "relative-touch",
		summary: "re-centre buy-touch probability on each historical spot price",
		apply:   func(o *evalOpts, _ map[string]float64) { o.relativeTouch = true },
	},
	{
		name:    "wide-grid",
		summary: "price over QGrid unioned with spread-anchored plans, not QGrid alone",
		apply:   func(o *evalOpts, _ map[string]float64) { o.wideGrid = true },
	},
	{
		name: "joint-paths",
		summary: "price each plan on paired historical buy-then-sell paths: the sell starts at the buy's close " +
			"or deadline with the units bought, and the Score is the valuation-inclusive profit's lower bound " +
			"over mean physical Slot time",
		apply: func(o *evalOpts, _ map[string]float64) { o.jointPaths = true },
	},
	{
		name: "live-rerank",
		summary: "after each live allocation, re-size every remaining candidate to what the gold left and its " +
			"remaining Buy limit allow, re-read its fill time and profit at that size, and rerank before the " +
			"next pick; the price grid and each proposal are the control's",
		apply:      func(o *evalOpts, _ map[string]float64) { o.liveCurves = true },
		rerankLive: true,
	},
	{
		name: "feasible-alternatives",
		summary: "run the Quote checks on every priced plan, at its searched size and at the Buy limit, before " +
			"choosing; keep the feasible plans no other dominates on profit, capital, Slot time and residual " +
			"Holding, choose the best Score among them, and let live-rerank's walk place at most one of them " +
			"per item at the size the gold and remaining Buy limit left allow",
		apply:      func(o *evalOpts, _ map[string]float64) { o.liveCurves, o.alternatives = true, true },
		rerankLive: true,
	},
}

func lookupExperiment(name string) (experimentDef, bool) {
	for _, d := range experiments {
		if d.name == name {
			return d, true
		}
	}
	return experimentDef{}, false
}

// ExperimentNames are the registered experiment names, in listing order.
func ExperimentNames() []string {
	out := make([]string, len(experiments))
	for i, d := range experiments {
		out[i] = d.name
	}
	return out
}

// ValidExperiments lists every registered experiment with its parameters,
// one per line, in the form ParseExperiment accepts.
func ValidExperiments() string {
	var b strings.Builder
	b.WriteString("valid experiments:")
	for _, d := range experiments {
		spec := d.name
		if len(d.params) > 0 {
			parts := make([]string, len(d.params))
			for i, p := range d.params {
				parts[i] = p.name + "=<" + p.doc + ">"
			}
			spec += ":" + strings.Join(parts, ",")
		}
		fmt.Fprintf(&b, "\n  %s\n      %s", spec, d.summary)
	}
	return b.String()
}

func experimentErr(format string, args ...any) error {
	return fmt.Errorf("%s\n%s", fmt.Sprintf(format, args...), ValidExperiments())
}

// NewExperiment validates name and params against the registry. An empty
// name with no params is the control.
func NewExperiment(name string, params map[string]float64) (Experiment, error) {
	if name == "" {
		if len(params) > 0 {
			return Experiment{}, experimentErr("experiment parameters given without an experiment name")
		}
		return Experiment{}, nil
	}
	d, ok := lookupExperiment(name)
	if !ok {
		return Experiment{}, experimentErr("unknown experiment %q", name)
	}
	declared := map[string]bool{}
	for _, p := range d.params {
		declared[p.name] = true
	}
	for k := range params {
		if !declared[k] {
			return Experiment{}, experimentErr("experiment %s: unknown parameter %q", name, k)
		}
	}
	out := make(map[string]float64, len(d.params))
	for _, p := range d.params {
		v, ok := params[p.name]
		if !ok {
			return Experiment{}, experimentErr("experiment %s: missing parameter %s", name, p.name)
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return Experiment{}, experimentErr("experiment %s: parameter %s=%v is not finite", name, p.name, v)
		}
		if d.windows != nil && v <= 0 {
			return Experiment{}, experimentErr("experiment %s: parameter %s=%v must be positive", name, p.name, v)
		}
		out[p.name] = v
	}
	return Experiment{name: name, params: out}, nil
}

// ParseExperiment reads the spec form String prints: "name" or
// "name:key=value,key=value". An empty spec is the control.
func ParseExperiment(spec string) (Experiment, error) {
	spec = strings.TrimSpace(spec)
	name, rawParams, hasParams := strings.Cut(spec, ":")
	params := map[string]float64{}
	if hasParams {
		for kv := range strings.SplitSeq(rawParams, ",") {
			k, raw, ok := strings.Cut(strings.TrimSpace(kv), "=")
			k, raw = strings.TrimSpace(k), strings.TrimSpace(raw)
			if !ok || k == "" {
				return Experiment{}, experimentErr("experiment %s: parameter %q is not key=value", name, kv)
			}
			if _, dup := params[k]; dup {
				return Experiment{}, experimentErr("experiment %s: parameter %s given twice", name, k)
			}
			v, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return Experiment{}, experimentErr("experiment %s: parameter %s=%q is not a number", name, k, raw)
			}
			params[k] = v
		}
	}
	if spec != "" && name == "" {
		return Experiment{}, experimentErr("experiment spec %q has no name", spec)
	}
	return NewExperiment(name, params)
}

// IsControl reports whether e is the shipped control.
func (e Experiment) IsControl() bool { return e.name == "" }

// Name is the registered experiment name, empty for the control.
func (e Experiment) Name() string { return e.name }

// String is the canonical spec ParseExperiment reads back, with parameters
// sorted by key, or "control".
func (e Experiment) String() string {
	if e.IsControl() {
		return "control"
	}
	if len(e.params) == 0 {
		return e.name
	}
	keys := make([]string, 0, len(e.params))
	for k := range e.params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.FormatFloat(e.params[k], 'g', -1, 64)
	}
	return e.name + ":" + strings.Join(parts, ",")
}

// Identity is e's reportable form, nil for the control so a control report
// carries no experiment field at all.
func (e Experiment) Identity() *ExperimentIdentity {
	if e.IsControl() {
		return nil
	}
	params := make(map[string]float64, len(e.params))
	maps.Copy(params, e.params)
	return &ExperimentIdentity{Name: e.name, Params: params}
}

// EvaluateExperiment is Evaluate under exp. The control calls Evaluate
// directly; a variant starts from the shipped options and changes only what
// its registry entry names.
func EvaluateExperiment(exp Experiment, item ItemMeta, s5m, s1h series.MarketSeries, latest *Latest, cfg *config.Config, now float64) Evaluation {
	if exp.IsControl() {
		return Evaluate(item, s5m, s1h, latest, cfg, now)
	}
	d, ok := lookupExperiment(exp.name)
	if !ok {
		// Unreachable: an Experiment with a name exists only through
		// NewExperiment, which checked the registry.
		panic("evaluate: unregistered experiment " + exp.name)
	}
	cfg = exp.PinWindows(cfg)
	o := defaultOpts(cfg)
	if d.apply != nil {
		d.apply(&o, exp.params)
	}
	return evaluate(item, s5m, s1h, latest, cfg, now, o)
}

// PinWindows is cfg priced at the windows e pins: a copy whose
// HorizonHours and SellWindowHours are the pinned buy and sell windows, so
// every reader of the windows -- the fill windows, the half_life check,
// drift's per-horizon scale and a replay's Offer deadlines -- agrees. It
// returns cfg itself for an experiment that pins none, the control
// included.
func (e Experiment) PinWindows(cfg *config.Config) *config.Config {
	d, ok := lookupExperiment(e.name)
	if !ok || d.windows == nil {
		return cfg
	}
	pinned := *cfg
	pinned.HorizonHours, pinned.SellWindowHours = d.windows(e.params)
	return &pinned
}
