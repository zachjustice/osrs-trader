package journal

import (
	"container/list"
	"context"
	"database/sql/driver"
	"fmt"
)

// stmtCacheConnector keeps each physical connection's most recently used
// prepared statements, so a query the journal has run before on that
// connection skips SQLite's parse and plan. database/sql over
// modernc.org/sqlite otherwise prepares and finalizes every statement on each
// call; under the load harness that was about 18 % of flip web's CPU (#608).
//
// The cache lives inside the driver connection rather than in *sql.Stmt
// values, so it serves pool reads, *sql.Conn transactions (withImmediateTx)
// and dynamic SQL alike without changing a call site. A statement belongs to
// its connection: database/sql closes the connection, and with it every
// statement cached on it, when it retires one, including one discarded
// through conn.Raw returning driver.ErrBadConn.
type stmtCacheConnector struct {
	base     driver.Connector
	capacity int
}

// stmtCacheCapacity bounds the statements one connection keeps. The Plugin
// requests BenchmarkPluginRequests sends left about 70 on a connection;
// dynamic IN lists add more, and the least recently used are finalized first.
const stmtCacheCapacity = 128

// A capacity below one would finalize each statement before running it.
func newStmtCacheConnector(base driver.Connector, capacity int) driver.Connector {
	return &stmtCacheConnector{base: base, capacity: max(capacity, 1)}
}

func (c *stmtCacheConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	sc, ok := conn.(sqliteConn)
	if !ok {
		conn.Close()
		return nil, fmt.Errorf("journal: driver connection %T lacks the context methods the statement cache needs", conn)
	}
	return &cachingConn{sqliteConn: sc, capacity: c.capacity,
		byQuery: map[string]*list.Element{}, lru: list.New()}, nil
}

func (c *stmtCacheConnector) Driver() driver.Driver { return c.base.Driver() }

// sqliteConn is what modernc.org/sqlite's connection implements and
// database/sql looks for; cachingConn forwards all of it.
type sqliteConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// cachingConn needs no lock of its own: database/sql holds the driver
// connection's lock around every call on it and on the rows read from it.
type cachingConn struct {
	sqliteConn
	capacity int
	byQuery  map[string]*list.Element // of *cachedStmt
	lru      *list.List               // front is most recently used
}

type cachedStmt struct {
	query string
	stmt  driver.Stmt
	// inUse marks a statement whose rows are open: SQLite steps them from the
	// statement itself, so it cannot run again, or be finalized, until they
	// close. evicted defers an eviction's finalize to that close.
	inUse, evicted bool
}

// cached returns the connection's prepared statement for query, preparing and
// keeping it on first use, or nil while the kept one is in use.
func (c *cachingConn) cached(ctx context.Context, query string) (*cachedStmt, error) {
	if e, ok := c.byQuery[query]; ok {
		c.lru.MoveToFront(e)
		if cs := e.Value.(*cachedStmt); !cs.inUse {
			return cs, nil
		}
		return nil, nil
	}
	stmt, err := c.sqliteConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	cs := &cachedStmt{query: query, stmt: stmt}
	c.byQuery[query] = c.lru.PushFront(cs)
	if c.lru.Len() > c.capacity {
		c.evict(c.lru.Back().Value.(*cachedStmt))
	}
	return cs, nil
}

// evict drops cs from the cache and finalizes it, or has its rows do so
// when they close. An error finalizing (here or in Close) is SQLite repeating
// the statement's last failure, already reported.
func (c *cachingConn) evict(cs *cachedStmt) {
	c.lru.Remove(c.byQuery[cs.query])
	delete(c.byQuery, cs.query)
	if cs.inUse {
		cs.evicted = true
		return
	}
	_ = cs.stmt.Close()
}

func (c *cachingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	cs, err := c.cached(ctx, query)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return c.sqliteConn.ExecContext(ctx, query, args)
	}
	return cs.stmt.(driver.StmtExecContext).ExecContext(ctx, args)
}

func (c *cachingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	cs, err := c.cached(ctx, query)
	if err != nil {
		return nil, err
	}
	if cs == nil {
		return c.sqliteConn.QueryContext(ctx, query, args)
	}
	rows, err := cs.stmt.(driver.StmtQueryContext).QueryContext(ctx, args)
	if err != nil {
		return nil, err
	}
	cs.inUse = true
	return &cachedRows{Rows: rows, cs: cs}, nil
}

// cachedRows frees its statement for the next call when it closes, or
// finalizes it if the cache let it go meanwhile.
type cachedRows struct {
	driver.Rows
	cs *cachedStmt
}

func (r *cachedRows) Close() error {
	err := r.Rows.Close()
	r.cs.inUse = false
	if r.cs.evicted {
		_ = r.cs.stmt.Close()
	}
	return err
}

// Close finalizes the cached statements before the connection, which SQLite
// would otherwise keep alive as a zombie until they were. database/sql closes
// a connection only once no rows are open on it.
func (c *cachingConn) Close() error {
	for e := c.lru.Front(); e != nil; e = e.Next() {
		_ = e.Value.(*cachedStmt).stmt.Close()
	}
	c.lru.Init()
	clear(c.byQuery)
	return c.sqliteConn.Close()
}
