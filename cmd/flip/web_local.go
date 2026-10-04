package main

// This file is the command-side half of the temporary RuneLite localhost
// compatibility adapter. Keeping it separate makes the removal TODO a file
// deletion rather than a security-sensitive edit throughout production web.
//
// TODO(#6,#9,#11): delete this file, the runWeb selection branch, and
// internal/tradelog/web/insecure_local.go.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/evaluate"
	"github.com/zachjustice/osrs-trader/internal/journal"
	"github.com/zachjustice/osrs-trader/internal/snapshot"
	tlweb "github.com/zachjustice/osrs-trader/internal/tradelog/web"
)

const localWebUserEnv = "FLIP_WEB_LOCAL_USER_ID"

func localWebUserID() string {
	return strings.TrimSpace(os.Getenv(localWebUserEnv))
}

type localWebHooks struct {
	cfg *config.Config
	// fetch and score are the tick's market fetch and model pass. Nil
	// selects production's fetchStage and evaluate.EvaluateGlobal; a test
	// substitutes counting fakes.
	fetch func(ctx context.Context) (*snapshot.Inputs, error)
	score snapshot.Scorer
}

// RunPipelineTiers is one scheduler tick: exactly one market fetch, then
// one model pass per admitted item per tier, from which both the shared
// Market Snapshots and the live shortlist are built (scoreTiers).
func (h *localWebHooks) RunPipelineTiers(ctx context.Context, remainingGold int64, remainingSlots int,
	recentBuys map[int64]int64, tiers []int) (map[int]tlweb.TierScored, error) {
	fetch, score := h.fetch, h.score
	if fetch == nil {
		fetch = func(ctx context.Context) (*snapshot.Inputs, error) { return fetchStage(ctx, h.cfg, nil) }
	}
	if score == nil {
		score = evaluate.EvaluateGlobal
	}
	in, err := fetch(ctx)
	if err != nil {
		return nil, err
	}
	return scoreTiers(in, h.cfg, score, remainingGold, remainingSlots, recentBuys, tiers)
}

func (h *localWebHooks) LiveRemaining(_ context.Context, u *journal.UserJournal) (int64, int, tlweb.LiveRemainingSummary, error) {
	remainingGold, remainingSlots, summary, err := liveRemaining(h.cfg, u)
	if err != nil {
		return 0, 0, tlweb.LiveRemainingSummary{}, err
	}
	return remainingGold, remainingSlots, tlweb.LiveRemainingSummary{
		RecentBuys: summary.RecentBuys,
		OpenOffers: summary.OpenOffers,
	}, nil
}

func (h *localWebHooks) EvaluateItem(ctx context.Context, query string, horizonMinutes int) (*evaluate.Evaluation, error) {
	tierCfg, err := h.cfg.TierConfig(horizonMinutes)
	if err != nil {
		return nil, err
	}
	return evaluateItem(ctx, tierCfg, query, false)
}

// runInsecureLocalWeb is the temporary bridge for the current RuneLite
// plugin. The env var both enables the bypass and supplies its one fixed
// Account; no request can select another owner. It intentionally skips TLS
// and authentication because the current plugin supports neither.
func runInsecureLocalWeb(cmd *cobra.Command, rawUserID string) error {
	addr, err := insecureLocalAddr(os.Getenv("FLIP_WEB_ADDR"))
	if err != nil {
		return err
	}
	cfg, err := resolveConfigOnly("")
	if err != nil {
		return err
	}
	userID, err := resolveOwnerID(cfg, rawUserID)
	if err != nil {
		return err
	}

	hooks := &localWebHooks{cfg: cfg}
	srv := tlweb.NewServer(tlweb.Config{
		JournalPath: cfg.JournalPath,
		UserID:      userID,
		Cfg:         cfg,
		Hooks:       hooks,
		GitSHA:      gitSHA(),
		Semantics:   scoringSemantics,
	})
	defer srv.Close()

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	stopScheduler := srv.StartScheduler(ctx)
	defer stopScheduler()

	httpServer := &http.Server{Addr: addr, Handler: srv.InsecureLocalHandler()}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(cmd.OutOrStdout(), "WARNING: insecure local RuneLite compatibility mode for Account %s\n", userID)
	fmt.Fprintf(cmd.OutOrStdout(), "Serving on http://%s\n", addr)
	err = httpServer.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func insecureLocalAddr(raw string) (string, error) {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		addr = "127.0.0.1:8000"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("FLIP_WEB_ADDR must be a loopback host:port in local compatibility mode: %w", err)
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("FLIP_WEB_ADDR must use a numeric loopback address in local compatibility mode, got %q", host)
	}
	return addr, nil
}
