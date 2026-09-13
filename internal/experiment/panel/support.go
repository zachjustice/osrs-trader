package panel

import (
	"encoding/gob"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// Env vars the experiment drivers read. They are env vars, not flags,
// because the drivers are tests: `go test ./internal/...` must stay fast
// and hermetic, so a driver with no PANEL_OUT set simply skips.
//
// They were STATECORR_OUT / STATECORR_END_TS until 2026-08-26, named after
// the first experiment that used them. They are the SHARED harness's
// variables and outlived that experiment, which has since been deleted
// (see the note in plans/done/2026_08_25-state-correction-log.md).
const (
	// EnvOut names the directory experiment artefacts are written to.
	EnvOut = "PANEL_OUT"
	// EnvEndTS pins the panel (see the package doc comment).
	EnvEndTS = "PANEL_END_TS"
	// EnvBuyRecencyHalfLifeH and EnvSellRecencyHalfLifeH decouple each
	// leg's RECENCY half-life, in hours, from that leg's fill window.
	// Absent means coupled, which is the shipped control. They set only
	// the weighting; the windows themselves stay cfg.HorizonHours and
	// cfg.SellWindowHours, because a quote scored over one window whose
	// label was simulated over another measures nothing (see BuildOptions).
	//
	// A value that is present but unparseable is a hard error, not a skip
	// and not a silent fallback: the failure mode this guards against is a
	// cell that reports itself as a decoupled arm while having quietly run
	// the coupled control.
	EnvBuyRecencyHalfLifeH  = "PANEL_BUY_RECENCY_HALF_LIFE_H"
	EnvSellRecencyHalfLifeH = "PANEL_SELL_RECENCY_HALF_LIFE_H"
	// EnvUser names the Account whose journaled candidate sets the panel is
	// built from. journal.db is shared, and a panel pooled across two
	// Accounts would compare a scoring change against a record neither of
	// them produced -- so this is required, exactly like the pinned end_ts,
	// rather than defaulted to whichever account happens to be first.
	EnvUser = "PANEL_USER"
)

// ErrNotConfigured means the experiment env vars are absent, i.e. this is
// an ordinary test run and the driver should skip.
var ErrNotConfigured = errors.New("panel: set PANEL_OUT, PANEL_END_TS and PANEL_USER to run experiments")

// Settings is one experiment run's environment: where to write artefacts
// and where the panel is pinned.
type Settings struct {
	OutDir string
	EndTS  int64
	// UserID is the Account the panel's ticks are read from (EnvUser).
	UserID auth.UserID
	// Root is the repo root, relative to a package directory two or three
	// levels down. Config paths are resolved against it.
	Root string
	// Build is the arm this run's panel is built under. Its zero value is
	// the shipped coupled control, so a driver that ignores it behaves
	// exactly as it did before this field existed.
	Build BuildOptions
}

// ArmLabel names the arm Build selects, for logging and for writing beside
// the gob. PanelPath is a fixed OutDir/panel.gob that downstream drivers
// read blindly, so two cells sharing one PANEL_OUT overwrite each other
// silently; the label is what makes a stale panel detectable.
func (s Settings) ArmLabel() string {
	b, sl := s.Build.BuyRecencyHalfLifeH, s.Build.SellRecencyHalfLifeH
	if b == nil && sl == nil {
		return "coupled"
	}
	f := func(p *float64) string {
		if p == nil {
			return "cfg"
		}
		return strconv.FormatFloat(*p, 'g', -1, 64)
	}
	return fmt.Sprintf("recency_half_life buy=%s sell=%s", f(b), f(sl))
}

// envHalfLife reads one optional half-life override. Absent (or empty) is
// nil, i.e. coupled. Non-positive is ALLOWED and means no recency weighting
// at all -- a legitimate arm, not a mistake to reject.
func envHalfLife(name string) (*float64, error) {
	raw := os.Getenv(name)
	if raw == "" {
		return nil, nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil, fmt.Errorf("panel: %s=%q is not a number: %w", name, raw, err)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, fmt.Errorf("panel: %s=%q is not finite", name, raw)
	}
	return &v, nil
}

// Env reads the experiment settings, or returns ErrNotConfigured.
func Env() (Settings, error) {
	dir := os.Getenv(EnvOut)
	if dir == "" {
		return Settings{}, ErrNotConfigured
	}
	endTS, err := strconv.ParseInt(os.Getenv(EnvEndTS), 10, 64)
	if err != nil || endTS <= 0 {
		return Settings{}, ErrNotConfigured
	}
	userID, err := auth.ParseUserID(os.Getenv(EnvUser))
	if err != nil {
		return Settings{}, ErrNotConfigured
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Settings{}, err
	}
	buyHL, err := envHalfLife(EnvBuyRecencyHalfLifeH)
	if err != nil {
		return Settings{}, err
	}
	sellHL, err := envHalfLife(EnvSellRecencyHalfLifeH)
	if err != nil {
		return Settings{}, err
	}
	return Settings{
		OutDir: dir, EndTS: endTS, UserID: userID, Root: filepath.Join("..", "..", ".."),
		Build: BuildOptions{BuyRecencyHalfLifeH: buyHL, SellRecencyHalfLifeH: sellHL},
	}, nil
}

// PanelPath is where Save writes and Load reads the built panel.
func (s Settings) PanelPath() string { return filepath.Join(s.OutDir, "panel.gob") }

// Save writes the built panel for later drivers to reuse. Building takes
// minutes; every analysis after the first reads this instead.
func (s Settings) Save(samples []Sample) error {
	f, err := os.Create(s.PanelPath())
	if err != nil {
		return err
	}
	defer f.Close()
	return gob.NewEncoder(f).Encode(samples)
}

// Load reads a previously built panel.
func (s Settings) Load() ([]Sample, error) {
	f, err := os.Open(s.PanelPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var samples []Sample
	if err := gob.NewDecoder(f).Decode(&samples); err != nil {
		return nil, err
	}
	return samples, nil
}

// Write saves one artefact into the run's output directory.
func (s Settings) Write(name, body string) error {
	return os.WriteFile(filepath.Join(s.OutDir, name), []byte(body), 0o644)
}

// Tradable is the candidate filter every arm shares: labelled (so an
// outcome exists), admitted by the control's own check table (so no arm
// can trade what the strategy itself would refuse), and sized to at least
// one unit.
func Tradable(s Sample) bool {
	return s.Labelled && s.Reject == "" && s.Qty() >= 1
}

// ByTick groups tradable samples by scoring moment and returns the ordered
// tick list alongside.
func ByTick(samples []Sample) (map[int64][]Sample, []Tick) {
	byTick := map[int64][]Sample{}
	for _, s := range samples {
		if Tradable(s) {
			byTick[s.RunTS] = append(byTick[s.RunTS], s)
		}
	}
	tsList := make([]int64, 0, len(byTick))
	for ts := range byTick {
		tsList = append(tsList, ts)
	}
	sort.Slice(tsList, func(i, j int) bool { return tsList[i] < tsList[j] })
	ticks := make([]Tick, len(tsList))
	for i, ts := range tsList {
		ticks[i] = Tick{RunTS: ts}
	}
	return byTick, ticks
}

// RowsFor flattens the samples belonging to a set of ticks.
func RowsFor(byTick map[int64][]Sample, ticks []Tick) []Sample {
	var out []Sample
	for _, t := range ticks {
		out = append(out, byTick[t.RunTS]...)
	}
	return out
}

// FilterTicks narrows every tick's candidate pool to those matching keep.
func FilterTicks(byTick map[int64][]Sample, keep func(Sample) bool) map[int64][]Sample {
	out := make(map[int64][]Sample, len(byTick))
	for ts, rows := range byTick {
		for _, s := range rows {
			if keep(s) {
				out[ts] = append(out[ts], s)
			}
		}
	}
	return out
}

// Margin is a candidate's after-tax take-home as a fraction of buy price.
func Margin(s Sample) float64 {
	if s.Buy() <= 0 {
		return 0
	}
	return s.NetUnit() / float64(s.Buy())
}

// Medians returns the median full_flow and margin over rows. Callers pass
// the TRAINING split when the result will define a segment boundary, so
// the cut is never chosen with knowledge of the evaluation period.
func Medians(rows []Sample) (flow, marg float64) {
	if len(rows) == 0 {
		return 0, 0
	}
	f := make([]float64, 0, len(rows))
	m := make([]float64, 0, len(rows))
	for _, s := range rows {
		f = append(f, s.FullFlow())
		m = append(m, Margin(s))
	}
	sort.Float64s(f)
	sort.Float64s(m)
	return f[len(f)/2], m[len(m)/2]
}

// Status buckets one sample's outcome the way flip grade does.
func Status(s Sample) string {
	switch {
	case !s.YBuy:
		return "no_fill"
	case !s.YSell:
		return "buy_only"
	default:
		return "filled"
	}
}

// PctDelta is the percentage change from ctl to exp.
//
// ALWAYS report this beside the absolute difference. A window where the
// control earns little inflates a modest absolute gain into a large
// percentage — see the package doc comment for the case where the two
// framings disagreed by a factor of eighteen.
func PctDelta(exp, ctl float64) float64 {
	if ctl == 0 || math.IsNaN(ctl) || math.IsNaN(exp) {
		return math.NaN()
	}
	return (exp - ctl) / math.Abs(ctl) * 100
}

// BoolF maps a label to 0/1 for calibration arithmetic.
func BoolF(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
