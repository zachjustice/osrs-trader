package statecorr_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/config"
	"github.com/zachjustice/osrs-trader/internal/experiment/panel"
)

func setup(t *testing.T) (panel.Settings, *config.Config) {
	t.Helper()
	env, err := panel.Env()
	if errors.Is(err, panel.ErrNotConfigured) {
		t.Skip(err.Error())
	}
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(filepath.Join(env.Root, "config.yaml"), config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBPath = filepath.Join(env.Root, cfg.DBPath)
	cfg.JournalPath = filepath.Join(env.Root, cfg.JournalPath)
	return env, cfg
}

func mustLoad(t *testing.T, env panel.Settings) []panel.Sample {
	t.Helper()
	samples, err := env.Load()
	if err != nil {
		t.Fatalf("build the panel first (TestBuildPanel): %v", err)
	}
	return samples
}
