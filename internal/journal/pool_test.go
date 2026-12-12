package journal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
)

// Connections used at once by as many concurrent callers as flip web runs
// stay open for the next ones, rather than being closed and reopened (each
// reopen reparses the schema and starts a fresh page cache).
func TestJournalKeepsConcurrentConnectionsForReuse(t *testing.T) {
	j := newTestJournal(t)
	ctx := context.Background()
	hold := func() {
		t.Helper()
		conns := make([]*sql.Conn, journalIdleConns)
		for i := range conns {
			c, err := j.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := c.PingContext(ctx); err != nil {
				t.Fatal(err)
			}
			conns[i] = c
		}
		for _, c := range conns {
			if err := c.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}

	hold()
	opened := j.db.Stats().OpenConnections
	hold()
	stats := j.db.Stats()
	if stats.MaxIdleClosed != 0 {
		t.Fatalf("closed %d connections for exceeding the idle limit, want 0", stats.MaxIdleClosed)
	}
	if stats.OpenConnections != opened || stats.Idle != opened {
		t.Fatalf("open %d, idle %d after reuse; want the %d connections opened the first time, all idle",
			stats.OpenConnections, stats.Idle, opened)
	}
}

// The journal's connections keep their prepared statements, and an Account
// read runs again after the connection that prepared it was thrown away.
func TestJournalReadRunsAgainAfterItsConnectionWasThrownAway(t *testing.T) {
	j := newTestJournal(t)
	seedUser(t, j, "u-1", "a@example.com", "A", "active", "user", 1)
	j.db.SetMaxOpenConns(1)
	ctx := context.Background()
	lookup := func() {
		t.Helper()
		u, err := j.Accounts().LookupUserContext(ctx, "u-1")
		if err != nil || u == nil || u.UserID != "u-1" {
			t.Fatalf("LookupUser = %+v, %v; want u-1", u, err)
		}
	}
	lookup()
	conn, err := j.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Raw(func(dc any) error {
		if _, ok := dc.(*cachingConn); !ok {
			t.Errorf("journal connection is %T, want one that keeps prepared statements", dc)
		}
		return driver.ErrBadConn
	})
	conn.Close()
	lookup()
}
