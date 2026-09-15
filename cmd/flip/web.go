package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/tradelog/flipcopilot"
	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

// cliHooks implements tradelog/web.Hooks by closing over cmd/flip's own
// fetch/evaluate pipeline -- see internal/tradelog/web's package doc
// comment for why the dependency runs this direction (Hooks avoids an
// import cycle).
type cliHooks struct {
	cfg        *config.Config
	livePath   string
	backupPath string
	// gate suppresses a re-import of unchanged plugin history. `flip web`
	// is the only long-lived liveRemaining caller, and the only one that
	// calls it often enough for the repeat imports to cost anything -- see
	// importGate's doc comment.
	gate *importGate
}

// RunPipelineTiers pays for the horizon-independent fetch ONCE and scores
// it at every requested tier -- the whole reason cmd/flip's pipeline is
// split into fetchStage/scoreStage (plans/done/2026_08_29-trade-horizon-tiers.md). The
// dominant per-tick cost (~400 HTTP GETs plus the prefilter scan over
// market.db) is therefore paid once no matter how many tiers the operator
// configures.
func (h *cliHooks) RunPipelineTiers(ctx context.Context, remainingGold int64, remainingSlots int,
	recentBuys map[int64]int64, tiers []int) (map[int]tlweb.TierScored, error) {
	f, err := fetchStage(ctx, h.cfg, nil)
	if err != nil {
		return nil, err
	}
	out := make(map[int]tlweb.TierScored, len(tiers))
	for _, minutes := range tiers {
		tierCfg, err := h.cfg.TierConfig(minutes)
		if err != nil {
			return nil, err
		}
		res := scoreStage(f, tierCfg, &remainingGold, &remainingSlots, recentBuys, false)
		out[minutes] = tlweb.TierScored{Evaluated: res.Evaluated, Picks: res.Picks}
	}
	return out, nil
}

func (h *cliHooks) LiveRemaining(ctx context.Context, u *journal.UserJournal) (int64, int, tlweb.LiveRemainingSummary, error) {
	rg, rs, summ, err := liveRemaining(h.cfg, h.livePath, h.backupPath, h.gate, u)
	if err != nil {
		return 0, 0, tlweb.LiveRemainingSummary{}, err
	}
	return rg, rs, tlweb.LiveRemainingSummary{RecentBuys: summ.RecentBuys, OpenOffers: summ.OpenOffers}, nil
}

func (h *cliHooks) EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error) {
	tierCfg, err := h.cfg.TierConfig(horizonMinutes)
	if err != nil {
		return nil, err
	}
	return evaluateItem(ctx, tierCfg, query, false)
}

func newWebCmd() *cobra.Command {
	var configPath string
	var userID string
	var host string
	var port int
	var journalPath string
	var pluginFile string
	var backupFile string

	cmd := &cobra.Command{
		Use:   "web",
		Short: "Start the flip trade-log web app",
	}
	cmd.Flags().StringVarP(&configPath, "config", "c", "", "YAML config file (default: config.yaml if present)")
	addUserFlag(cmd, &userID)
	cmd.Flags().StringVar(&host, "host", "127.0.0.1", "Bind host")
	cmd.Flags().IntVar(&port, "port", 8000, "Bind port")
	cmd.Flags().StringVar(&journalPath, "journal-path", "", "Journal DB path (overrides config.journal_path; default data/journal.db)")
	cmd.Flags().StringVar(&pluginFile, "plugin-file", "", "Path to the Flip Copilot plugin's live offer JSON (default ~/.runelite/flipcopilot/trades.json)")
	cmd.Flags().StringVar(&backupFile, "backup-file", "", "Path to the Flip Copilot plugin's backup offer JSON (pass '' to skip)")

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		cfg, err := resolveConfig(configPath, 0, false, 0, false, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		db := journalPath
		if db == "" {
			db = cfg.JournalPath
		}
		live := pluginFile
		if live == "" {
			live = flipcopilot.DefaultLivePath
		}
		backup := flipcopilot.DefaultBackupPath
		if cmd.Flags().Changed("backup-file") {
			backup = backupFile
		}

		// The server serves exactly one Account, selected here and validated
		// against the journal before it binds a port. That is an operator
		// choice made at startup, not a request-time one: this build has no
		// browser login yet, and the one thing a shared journal must never
		// do is let an unauthenticated caller name an owner. The validation
		// handle is closed immediately -- the server opens and retains its
		// own pool for the process lifetime.
		ownerCfg := *cfg
		ownerCfg.JournalPath = db
		ownerID, err := resolveOwnerID(&ownerCfg, userID)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		hooks := &cliHooks{cfg: cfg, livePath: live, backupPath: backup, gate: &importGate{}}
		srv := tlweb.NewServer(tlweb.Config{
			JournalPath: db, UserID: ownerID, LivePath: live, BackupPath: backup, Cfg: cfg, Hooks: hooks,
			GitSHA: gitSHA(), Semantics: cliSemantics,
		})

		ctx, cancel := context.WithCancel(context.Background())
		stopScheduler := srv.StartScheduler(ctx)

		httpServer := &http.Server{Addr: fmt.Sprintf("%s:%d", host, port), Handler: srv.Handler()}
		fmt.Printf("Serving on http://%s:%d — plugin file: %s\n", host, port, live)

		errCh := make(chan error, 1)
		go func() { errCh <- httpServer.ListenAndServe() }()

		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

		select {
		case <-sigCh:
		case err := <-errCh:
			if err != nil && err != http.ErrServerClosed {
				fmt.Fprintln(os.Stderr, err)
			}
		}

		cancel()
		stopScheduler()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer shutdownCancel()
		_ = httpServer.Shutdown(shutdownCtx)
		return srv.Close()
	}

	return cmd
}
