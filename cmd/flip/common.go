package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zachjustice/quality-flipping-algorithm/internal/config"
)

func printJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return
	}
	fmt.Println(string(b))
}

// DefaultConfigPath is the implicit config file loaded when --config isn't
// passed and the file exists.
const DefaultConfigPath = "config.yaml"

// commonFlags is the --config/--gold/--slots/--members(/--no-members)/--f2p-world
// options used by `flip explain`.
type commonFlags struct {
	configPath string
	gold       int64
	slots      int
	members    bool
	noMembers  bool
	f2pWorld   bool
	// horizon is the trade-horizon tier in minutes (--horizon). Zero means
	// "the config's default tier" -- see resolveTier.
	horizon int
}

func addCommonConfigFlags(cmd *cobra.Command) *commonFlags {
	cf := &commonFlags{}
	cmd.Flags().StringVarP(&cf.configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	cmd.Flags().Int64Var(&cf.gold, "gold", 0, "Available gold (overrides config)")
	cmd.Flags().IntVar(&cf.slots, "slots", 0, "GE slots (overrides config)")
	cmd.Flags().BoolVar(&cf.members, "members", false, "Members account (overrides config)")
	cmd.Flags().BoolVar(&cf.noMembers, "no-members", false, "Free-to-play account (overrides config)")
	cmd.Flags().BoolVar(&cf.f2pWorld, "f2p-world", false, "Current world restricts trading to F2P")
	addHorizonFlag(cmd, &cf.horizon)
	return cf
}

func (cf *commonFlags) resolve(cmd *cobra.Command) (*config.Config, error) {
	if !cmd.Flags().Changed("gold") || !cmd.Flags().Changed("slots") || !cmd.Flags().Changed("f2p-world") || cmd.Flags().Changed("members") == cmd.Flags().Changed("no-members") {
		return nil, fmt.Errorf("live trading inputs require --gold, --slots, --f2p-world=true|false and exactly one of --members or --no-members")
	}
	var membersOverride *bool
	if cmd.Flags().Changed("members") {
		v := cf.members
		membersOverride = &v
	}
	if cmd.Flags().Changed("no-members") {
		v := !cf.noMembers
		membersOverride = &v
	}
	cfg, err := resolveConfig(cf.configPath, cf.gold, cmd.Flags().Changed("gold"),
		cf.slots, cmd.Flags().Changed("slots"), membersOverride)
	if err != nil {
		return nil, err
	}
	if cf.f2pWorld {
		cfg.Members = false
	}
	usable := 3
	if cfg.Members {
		usable = 8
	}
	if cf.slots < 0 || cf.slots > usable {
		return nil, fmt.Errorf("--slots must be between 0 and %d for the current game context", usable)
	}
	return resolveTier(cfg, cf.horizon)
}

func (cf *commonFlags) liveMembers(cmd *cobra.Command) bool {
	if cmd.Flags().Changed("members") {
		return cf.members
	}
	return !cf.noMembers
}

// horizonFlagHelp is the shared --horizon flag description. The valid
// values are not listed here because they are the OPERATOR's tier list, not
// a compiled-in set; naming a wrong one prints the configured list.
const horizonFlagHelp = "Trade-horizon tier in minutes, covering both legs (default: config's default_trade_horizon_minutes)"

func addHorizonFlag(cmd *cobra.Command, target *int) {
	cmd.Flags().IntVar(target, "horizon", 0, horizonFlagHelp)
}

// resolveTier prices cfg at the tier the caller named, or leaves it at the
// config's own default tier when minutes is zero (the flag's unset value).
// A tier the config does not list is a hard error naming the ones it does
// -- never snapped to the nearest, since the caller would then silently
// receive numbers priced under a window they did not ask for.
func resolveTier(cfg *config.Config, minutes int) (*config.Config, error) {
	if minutes == 0 {
		minutes = cfg.DefaultTradeHorizonMinutes
	}
	return cfg.TierConfig(minutes)
}

// resolveConfigOnly loads the operator config with no strategy overrides at
// all -- for commands like `web` that need a path out of the config (the
// journal) but have no gold, slots, members or horizon of their own. It
// exists so those callers don't have to spell six placeholder arguments
// whose values they don't have.
func resolveConfigOnly(configPath string) (*config.Config, error) {
	return resolveConfig(configPath, 0, false, 0, false, nil)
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
