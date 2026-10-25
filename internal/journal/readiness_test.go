package journal

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestCheckReadyAnswersOnlyAtThisBuildsSchemaVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.db")
	j, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if err := j.CheckReady(context.Background()); err != nil {
		t.Fatalf("CheckReady on a current journal: %v", err)
	}

	// Another process restamping the file under a running server leaves its
	// pool open on a schema this build does not understand.
	other, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := other.Exec("PRAGMA user_version = 9999"); err != nil {
		t.Fatal(err)
	}
	if err := j.CheckReady(context.Background()); err == nil {
		t.Error("CheckReady on a journal at another schema version succeeded")
	}
}

func TestCheckReadyHonorsItsContext(t *testing.T) {
	j, err := Open(filepath.Join(t.TempDir(), "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := j.CheckReady(ctx); err == nil {
		t.Error("CheckReady with a canceled context succeeded")
	}
}
