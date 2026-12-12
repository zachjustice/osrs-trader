package journal

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"modernc.org/sqlite"
)

// countingConnector wraps the real sqlite connector and counts what reaches
// SQLite: statements prepared, and statements prepared but not yet closed.
type countingConnector struct {
	driver.Connector
	mu       sync.Mutex
	prepared int
	open     int
}

func (c *countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{sqliteConn: conn.(sqliteConn), counter: c}, nil
}

func (c *countingConnector) preparedKept() {
	c.mu.Lock()
	c.prepared++
	c.open++
	c.mu.Unlock()
}

func (c *countingConnector) closedKept() {
	c.mu.Lock()
	c.open--
	c.mu.Unlock()
}

func (c *countingConnector) preparedOneShot() {
	c.mu.Lock()
	c.prepared++
	c.mu.Unlock()
}

func (c *countingConnector) counts() (prepared, open int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.prepared, c.open
}

type countingConn struct {
	sqliteConn
	counter *countingConnector
}

func (c *countingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	s, err := c.sqliteConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	c.counter.preparedKept()
	return &countingStmt{Stmt: s, counter: c.counter}, nil
}

// A one-shot statement is prepared and closed inside the call.
func (c *countingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.counter.preparedOneShot()
	return c.sqliteConn.ExecContext(ctx, query, args)
}

func (c *countingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.counter.preparedOneShot()
	return c.sqliteConn.QueryContext(ctx, query, args)
}

type countingStmt struct {
	driver.Stmt
	counter *countingConnector
}

func (s *countingStmt) Close() error {
	s.counter.closedKept()
	return s.Stmt.Close()
}

func (s *countingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.Stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (s *countingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.Stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
}

// openCountingDB opens a scratch database through a statement cache of the
// given capacity over the counting connector.
func openCountingDB(t *testing.T, capacity int) (*sql.DB, *countingConnector) {
	t.Helper()
	base, err := sqlite.NewConnector(filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		t.Fatal(err)
	}
	counter := &countingConnector{Connector: base}
	db := sql.OpenDB(newStmtCacheConnector(counter, capacity))
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec("CREATE TABLE t (n INTEGER NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO t (n) VALUES (1), (2), (3)"); err != nil {
		t.Fatal(err)
	}
	return db, counter
}

func sumOver(t *testing.T, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) int {
	t.Helper()
	rows, err := q.QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	sum := 0
	for _, n := range readInts(t, rows, func() {}) {
		sum += n
	}
	return sum
}

// readInts reads and closes rows of one integer, calling each after every
// row while the rows are still open.
func readInts(t *testing.T, rows *sql.Rows, each func()) []int {
	t.Helper()
	defer rows.Close()
	var ns []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		ns = append(ns, n)
		each()
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ns
}

func TestStmtCacheReusesAStatementOnItsConnection(t *testing.T) {
	db, counter := openCountingDB(t, 8)
	db.SetMaxOpenConns(1)
	before, _ := counter.counts()
	for range 5 {
		if got := sumOver(t, db, "SELECT n FROM t WHERE n >= ?", 2); got != 5 {
			t.Fatalf("sum = %d, want 5", got)
		}
		if _, err := db.Exec("UPDATE t SET n = n WHERE n = ?", 1); err != nil {
			t.Fatal(err)
		}
	}
	if after, _ := counter.counts(); after-before != 2 {
		t.Fatalf("prepared %d statements for 2 queries run 5 times each, want 2", after-before)
	}
}

func TestStmtCacheKeepsAtMostItsCapacityPerConnection(t *testing.T) {
	db, counter := openCountingDB(t, 4)
	db.SetMaxOpenConns(1)
	for i := range 10 {
		if got := sumOver(t, db, fmt.Sprintf("SELECT n + %d FROM t WHERE n = 1", i)); got != 1+i {
			t.Fatalf("query %d = %d, want %d", i, got, 1+i)
		}
	}
	if _, open := counter.counts(); open != 4 {
		t.Fatalf("%d statements kept after 10 distinct queries, want the capacity, 4", open)
	}
	// The most recent query is still kept; the first was finalized.
	before, _ := counter.counts()
	sumOver(t, db, "SELECT n + 9 FROM t WHERE n = 1")
	if after, _ := counter.counts(); after != before {
		t.Fatalf("the most recently used statement was prepared again")
	}
	sumOver(t, db, "SELECT n + 0 FROM t WHERE n = 1")
	if after, _ := counter.counts(); after != before+1 {
		t.Fatalf("the least recently used statement was still kept")
	}
}

// A connection can run a query again while its first rows are still open (a
// transaction reading inside a loop over its own results); each read sees its
// own rows.
func TestStmtCacheRunsAQueryAgainWhileItsRowsAreOpen(t *testing.T) {
	db, _ := openCountingDB(t, 8)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	const query = "SELECT n FROM t ORDER BY n"
	outer, err := conn.QueryContext(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	seen := readInts(t, outer, func() {
		if got := sumOver(t, conn, query); got != 6 {
			t.Fatalf("inner read = %d, want 6", got)
		}
	})
	if fmt.Sprint(seen) != "[1 2 3]" {
		t.Fatalf("outer read %v, want [1 2 3]", seen)
	}
	if got := sumOver(t, conn, query); got != 6 {
		t.Fatalf("read after both closed = %d, want 6", got)
	}
}

// A statement pushed out of the cache while its rows are open is finalized
// once they close, not under them.
func TestStmtCacheEvictsAStatementInUseOnceItsRowsClose(t *testing.T) {
	db, counter := openCountingDB(t, 2)
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	outer, err := conn.QueryContext(ctx, "SELECT n FROM t ORDER BY n")
	if err != nil {
		t.Fatal(err)
	}
	seen := readInts(t, outer, func() {
		for i := range 3 {
			sumOver(t, conn, fmt.Sprintf("SELECT n + %d FROM t WHERE n = 1", i))
		}
	})
	if fmt.Sprint(seen) != "[1 2 3]" {
		t.Fatalf("outer read %v, want [1 2 3]", seen)
	}
	if _, open := counter.counts(); open != 2 {
		t.Fatalf("%d statements kept after the evicted one's rows closed, want the capacity, 2", open)
	}
}

// A connection thrown away through driver.ErrBadConn takes its statements
// with it, and the query runs again on the connection that replaces it.
func TestStmtCacheReleasesStatementsOfAThrownAwayConnection(t *testing.T) {
	db, counter := openCountingDB(t, 8)
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	const query = "SELECT n FROM t WHERE n >= ?"
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := sumOver(t, conn, query, 2); got != 5 {
		t.Fatalf("sum = %d, want 5", got)
	}
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	conn.Close()
	if _, open := counter.counts(); open != 0 {
		t.Fatalf("%d statements open after their connection was thrown away, want 0", open)
	}

	before, _ := counter.counts()
	if got := sumOver(t, db, query, 2); got != 5 {
		t.Fatalf("sum after the connection was thrown away = %d, want 5", got)
	}
	if after, open := counter.counts(); after != before+1 || open != 1 {
		t.Fatalf("prepared %d and kept %d on the replacement connection, want 1 and 1", after-before, open)
	}
	if stats := db.Stats(); stats.OpenConnections != 1 {
		t.Fatalf("%d connections open, want the 1 replacement", stats.OpenConnections)
	}
}
