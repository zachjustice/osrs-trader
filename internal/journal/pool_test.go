package journal

import (
	"context"
	"database/sql"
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

// The journal opens its connections through the statement cache. Nothing it
// returns shows a kept statement, so the connection's type is the only sign.
func TestJournalConnectionsKeepPreparedStatements(t *testing.T) {
	j := newTestJournal(t)
	conn, err := j.db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.Raw(func(dc any) error {
		if _, ok := dc.(*cachingConn); !ok {
			t.Errorf("journal connection is %T, want one that keeps prepared statements", dc)
		}
		return nil
	})
}
