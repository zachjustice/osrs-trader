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

func (m *methodLeak) DB() *sql.DB { return m.db }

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

type valueReceiverLeak struct{}

func (v *valueReceiverLeak) Pool() *sql.DB { return nil }

type byValue struct{}

func (b *byValue) Leaky() valueReceiverLeak { return valueReceiverLeak{} }

// TestCleanRepositoryHasNoViolations pins the other half of the guard: a
// repository that keeps its pool unexported and hands out only typed
// records and sub-repositories must report nothing. A guard that fired on
// ordinary repository shapes would be turned off, not fixed.
func TestCleanRepositoryHasNoViolations(t *testing.T) {
	if got := Violations(reflect.TypeOf((*cleanRepo)(nil))); len(got) != 0 {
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
			name: "exported method returning the pool",
			root: reflect.TypeOf((*methodLeak)(nil)),
			want: []string{"methodLeak.DB() hands out a connection pool (*sql.DB)"},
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
			name: "struct returned by value whose pointer method leaks",
			root: reflect.TypeOf((*byValue)(nil)),
			want: []string{"byValue.Leaky().Pool() hands out a connection pool (*sql.DB)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Violations(tc.root)
			if len(got) != len(tc.want) {
				t.Fatalf("Violations() = %v, want %v", got, tc.want)
			}
			for i := range got {
				if !strings.HasSuffix(got[i], tc.want[i]) {
					t.Errorf("Violations()[%d] = %q, want it to end with %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// TestViolationsTerminatesOnRecursiveTypes pins that a repository holding a
// reference back to itself -- or to a type that holds it -- is walked once
// rather than forever.
func TestViolationsTerminatesOnRecursiveTypes(t *testing.T) {
	if got := Violations(reflect.TypeOf((*recursive)(nil))); len(got) != 1 {
		t.Fatalf("Violations() = %v, want exactly the one leak", got)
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
