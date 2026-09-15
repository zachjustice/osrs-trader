package dbboundary

import (
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

// The types below are the guard's own test fixtures: one shape of leak per
// type, so that a change to the walk which stops catching a shape fails
// here rather than silently weakening the guarantee the journal and the
// market store depend on.

type cleanRepo struct {
	db      *sql.DB // unexported: encapsulated, and the whole point
	DBPath  string
	records []record
}

type record struct {
	ID   int64
	Name string
}

func (r *cleanRepo) Records() ([]record, error) { return r.records, nil }
func (r *cleanRepo) Close() error               { return nil }
func (r *cleanRepo) Sub() *cleanSub             { return &cleanSub{} }

type cleanSub struct{ db *sql.DB }

func (s *cleanSub) Count() (int, error) { return 0, nil }

type methodLeak struct{ db *sql.DB }

func (m *methodLeak) DB() *sql.DB   { return m.db }
func (m *methodLeak) Row() *sql.Row { return nil }

type fieldLeak struct {
	Tx *sql.Tx
}

type transitiveLeak struct{}

func (t *transitiveLeak) Sub() *leakySub { return &leakySub{} }

type leakySub struct{}

func (s *leakySub) Conn() (*sql.Conn, error) { return nil, nil }

type containerLeak struct{}

func (c *containerLeak) Statements() []*sql.Stmt           { return nil }
func (c *containerLeak) Cursors() map[string]*sql.Rows     { return nil }
func (c *containerLeak) Opener() func() (*sql.DB, error)   { return nil }
func (c *containerLeak) Safe() (map[int64][]record, error) { return nil, nil }

// callbackLeak is the shape a "a repository method is a transaction" rule
// is most likely to be broken by: the handle never appears in a result, so
// a walk that read only results would call this clean.
type callbackLeak struct{}

func (c *callbackLeak) InTx(fn func(*sql.Tx) error) error { return nil }
func (c *callbackLeak) Scan(fn func(record) error) error  { return nil }
func (c *callbackLeak) Accept(tx *sql.Tx) error           { return nil }

// Nested hands out a function that will itself feed a connection to a
// callback the caller supplies later -- a leak two flips deep.
func (c *callbackLeak) Nested() func(func(*sql.Conn) error) error { return nil }

// anonymousLeak returns a struct written inline, which belongs to no named
// package and so needs its own locality rule.
type anonymousLeak struct{}

func (a *anonymousLeak) Handles() struct{ DB *sql.DB } { return struct{ DB *sql.DB }{} }

type valueReceiverLeak struct{}

func (v *valueReceiverLeak) Pool() *sql.DB { return nil }

type byValue struct{}

func (b *byValue) Leaky() valueReceiverLeak { return valueReceiverLeak{} }

// migratorLeak is the object-shaped callback: the package calls a method on
// a value the CALLER implemented, so the package is what fills the argument.
// It is the same handout as func(*sql.Tx) error, wearing an interface.
type migratorLeak struct{}

type migrator interface{ Apply(*sql.Tx) error }

func (m *migratorLeak) Migrate(mig migrator) error                         { return nil }
func (m *migratorLeak) Inline(fn interface{ Open(*sql.Conn) error }) error { return nil }

// embeddedLeak reaches a handle through an embedded UNEXPORTED type. Go
// promotes such a type's exported fields to the outer struct, so a caller
// writes o.Hook and c.DB without ever naming the embedded type -- which is
// why the walk must descend into a field it cannot spell.
type embeddedLeak struct{}

func (e *embeddedLeak) Register(o options) error { return nil }
func (e *embeddedLeak) Config() settings         { return settings{} }

type options struct{ callbacks }

type callbacks struct{ Hook func(*sql.Tx) error }

type settings struct{ connection }

type connection struct{ DB *sql.DB }

// TestCleanRepositoryHasNoViolations pins the other half of the guard: a
// repository that keeps its pool unexported and hands out only typed
// records and sub-repositories must report nothing. A guard that fired on
// ordinary repository shapes would be turned off, not fixed.
func TestCleanRepositoryHasNoviolations(t *testing.T) {
	if got := violations(reflect.TypeOf((*cleanRepo)(nil))); len(got) != 0 {
		t.Errorf("clean repository reported violations: %v", got)
	}
}

func TestViolationsCatchesEachShapeOfLeak(t *testing.T) {
	for _, tc := range []struct {
		name string
		root reflect.Type
		want []string
	}{
		{
			name: "exported methods returning a handle",
			root: reflect.TypeOf((*methodLeak)(nil)),
			want: []string{
				"methodLeak.DB() hands out a connection pool (*sql.DB)",
				"methodLeak.Row() hands out a single-row result (*sql.Row)",
			},
		},
		{
			name: "exported field holding a transaction",
			root: reflect.TypeOf((*fieldLeak)(nil)),
			want: []string{"fieldLeak.Tx hands out a transaction (*sql.Tx)"},
		},
		{
			name: "connection reachable through a sub-repository",
			root: reflect.TypeOf((*transitiveLeak)(nil)),
			want: []string{"transitiveLeak.Sub().Conn() hands out a connection (*sql.Conn)"},
		},
		{
			name: "handles wrapped in slices, maps and closures",
			root: reflect.TypeOf((*containerLeak)(nil)),
			want: []string{
				"containerLeak.Cursors()[] hands out an open result cursor (*sql.Rows)",
				"containerLeak.Opener()() hands out a connection pool (*sql.DB)",
				"containerLeak.Statements()[] hands out a prepared statement (*sql.Stmt)",
			},
		},
		{
			name: "a transaction passed to a caller-supplied callback",
			root: reflect.TypeOf((*callbackLeak)(nil)),
			want: []string{
				"callbackLeak.InTx(...)'s callback hands out a transaction (*sql.Tx)",
				"callbackLeak.Nested()'s callback's callback hands out a connection (*sql.Conn)",
			},
		},
		{
			name: "handle inside an anonymous struct",
			root: reflect.TypeOf((*anonymousLeak)(nil)),
			want: []string{"anonymousLeak.Handles().DB hands out a connection pool (*sql.DB)"},
		},
		{
			name: "struct returned by value whose pointer method leaks",
			root: reflect.TypeOf((*byValue)(nil)),
			want: []string{"byValue.Leaky().Pool() hands out a connection pool (*sql.DB)"},
		},
		{
			name: "a handle passed to a method of a caller-supplied interface",
			root: reflect.TypeOf((*migratorLeak)(nil)),
			want: []string{
				"migratorLeak.Inline(...).Open(...) hands out a connection (*sql.Conn)",
				"migratorLeak.Migrate(...).Apply(...) hands out a transaction (*sql.Tx)",
			},
		},
		{
			name: "a handle promoted from an embedded unexported type",
			root: reflect.TypeOf((*embeddedLeak)(nil)),
			want: []string{
				"embeddedLeak.Config().DB hands out a connection pool (*sql.DB)",
				"embeddedLeak.Register(...).Hook's callback hands out a transaction (*sql.Tx)",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := violations(tc.root)
			if len(got) != len(tc.want) {
				t.Fatalf("violations() = %v, want %v", got, tc.want)
			}
			for i := range got {
				if !strings.HasSuffix(got[i], tc.want[i]) {
					t.Errorf("violations()[%d] = %q, want it to end with %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestViolationsTerminatesOnRecursiveTypes pins that a repository holding a
// reference back to itself -- or to a type that holds it -- is walked once
// rather than forever.
func TestViolationsTerminatesOnRecursiveTypes(t *testing.T) {
	if got := violations(reflect.TypeOf((*recursive)(nil))); len(got) != 1 {
		t.Fatalf("violations() = %v, want exactly the one leak", got)
	}
}

type recursive struct {
	Self *recursive
	Peer *recursivePeer
}

type recursivePeer struct {
	Back *recursive
	DB   *sql.DB
}
