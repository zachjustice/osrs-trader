package main

import (
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/config"
)

// DefaultConfigPath is the implicit config file loaded when --config isn't
// passed and the file exists.
const DefaultConfigPath = "config.yaml"

// cliSemantics is bumped whenever a journaled column's *meaning* changes,
// so journal rows from before and after grade under different calibration
// strata rather than being silently blended together.
const cliSemantics = 6

// commonFlags is the --config/--gold/--slots/--members(/--no-members)
// quartet shared by `run` and `explain`.
type commonFlags struct {
	configPath string
	gold       int64
	slots      int
	members    bool
	noMembers  bool
}

func addCommonConfigFlags(cmd *cobra.Command) *commonFlags {
	cf := &commonFlags{}
	cmd.Flags().StringVarP(&cf.configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Int64Var(&cf.gold, "gold", 0, "Available gold (overrides config)")
	cmd.Flags().IntVar(&cf.slots, "slots", 0, "GE slots (overrides config)")
	cmd.Flags().BoolVar(&cf.members, "members", false, "Members account (overrides config)")
	cmd.Flags().BoolVar(&cf.noMembers, "no-members", false, "Members account (overrides config)")
	return cf
}

func (cf *commonFlags) resolve(cmd *cobra.Command) (*config.Config, error) {
	var membersOverride *bool
	if cmd.Flags().Changed("members") {
		v := true
		membersOverride = &v
	}
	if cmd.Flags().Changed("no-members") {
		v := false
		membersOverride = &v
	}
	return resolveConfig(cf.configPath, cf.gold, cmd.Flags().Changed("gold"),
		cf.slots, cmd.Flags().Changed("slots"), membersOverride)
}

// resolveConfig loads DefaultConfigPath if --config wasn't given and the
// file exists, then applies any CLI overrides (which bypass the
// operator-surface check entirely).
func resolveConfig(configPath string, gold int64, goldSet bool, slots int, slotsSet bool, membersOverride *bool) (*config.Config, error) {
	path := configPath
	if path == "" {
		if _, err := os.Stat(DefaultConfigPath); err == nil {
			path = DefaultConfigPath
		}
	}
	var ov config.Overrides
	if goldSet {
		ov.AvailableGold = &gold
	}
	if slotsSet {
		ov.NSlots = &slots
	}
	ov.Members = membersOverride
	return config.LoadConfig(path, ov)
}

// fmtGP is 1.00M-style formatting above 1M, 1.0k-style above 10k,
// comma-grouped integer below that.
func fmtGP(v float64) string {
	av := math.Abs(v)
	if av >= 1_000_000 {
		return fmt.Sprintf("%.2fM", v/1_000_000)
	}
	if av >= 10_000 {
		return fmt.Sprintf("%.1fk", v/1_000)
	}
	return commaInt(int64(math.Round(v)))
}

// commaInt formats n with thousands separators (e.g. "1,234,567").
func commaInt(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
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

func wikiURL(id int64) string {
	return fmt.Sprintf("https://prices.runescape.wiki/osrs/item/%d", id)
}

// gitSHA is the commit of the code actually running, read via
// `git rev-parse HEAD` from the directory the compiled binary lives in,
// falling back to "(unknown)" on any failure -- git missing, not a repo,
// dirty worktree with no HEAD, etc.
func gitSHA() string {
	dir := "."
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Dir(exe)
	}
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "(unknown)"
	}
	return strings.TrimSpace(string(out))
}

// configToMap is the FULL resolved operator config (including infra
// plumbing fields), journaled verbatim as `runs.config_json`.
func configToMap(cfg *config.Config) map[string]any {
	blacklist := make([]int64, len(cfg.BlacklistIDs))
	copy(blacklist, cfg.BlacklistIDs)
	if blacklist == nil {
		blacklist = []int64{}
	}
	holdings := make([]map[string]any, 0, len(cfg.Holdings))
	for _, h := range cfg.Holdings {
		holdings = append(holdings, map[string]any{"id": h.ID, "qty": h.Qty, "avg_cost": h.AvgCost})
	}
	return map[string]any{
		"available_gold":      cfg.AvailableGold,
		"n_slots":             cfg.NSlots,
		"members":             cfg.Members,
		"horizon_hours":       cfg.HorizonHours,
		"sell_window_hours":   cfg.SellWindowHours,
		"min_profit_per_slot": cfg.MinProfitPerSlot,
		"min_net_margin":      cfg.MinNetMargin,
		"shortlist_size":      cfg.ShortlistSize,
		"blacklist_ids":       blacklist,
		"holdings":            holdings,
		"user_agent":          cfg.UserAgent,
		"db_path":             cfg.DBPath,
		"journal_path":        cfg.JournalPath,
		"cache_dir":           cfg.CacheDir,
		"concurrency":         cfg.Concurrency,
	}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
func round2(v float64) float64 { return math.Round(v*100) / 100 }
func round3(v float64) float64 { return math.Round(v*1000) / 1000 }

// formatFloat renders v with the minimal digits needed (no trailing
// zeros/exponent surprises), matching what --csv output needs for a float.
func formatFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func trimFloat(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
