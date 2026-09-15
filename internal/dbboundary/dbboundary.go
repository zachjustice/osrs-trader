// Package dbboundary turns "no raw database access escapes a repository
// package" from a review convention into a test that fails.
//
// Two packages in this tree own SQL: internal/journal owns journal.db and
// internal/store owns market.db. Everything the rest of the program is
// promised about those files -- that every personal row is reached through
// an Account-scoped handle, that the market cache stays re-derivable, that
// the schema has exactly one author -- holds only while no caller can
// obtain a *sql.DB, *sql.Tx, *sql.Conn, *sql.Stmt, *sql.Rows or *sql.Row
// of its own.
// A single accessor handing one out reduces all of it to a convention: the
// caller may then write whatever SQL it likes, against whatever owner it
// likes, and nothing in the type system notices.
//
// AssertNoRawAccess walks the exported surface reachable from one of those
// handles and fails the test if any of it yields a database handle. The
// walk is by REFLECTION rather than by grepping the tree for a named
// accessor, so it survives renames, needs no allow-list of blessed call
// sites, and covers an accessor nobody has thought of yet.
//
// # What counts as handing one out
//
// Direction is the whole question. A method that TAKES a *sql.Tx demands
// one the caller had to obtain elsewhere; a method that takes a
// func(*sql.Tx) error hands one over, because the package is what calls
// that callback. So the walk tracks which side of the call each position is
// on, flipping at every function boundary, and reports only the positions
// the package itself fills:
//
//   - results of exported methods, and exported struct fields -- including
//     the exported fields an embedded unexported type promotes into one;
//   - arguments the package passes to a caller-supplied callback, however
//     deeply that callback is nested, whether that callback arrives as a
//     func or as an interface whose methods the package calls;
//   - the element and key types of any pointer, slice, array, map or
//     channel in one of those positions.
//
// It follows those positions transitively through types declared in the
// root's own package, which is what keeps the walk finite and the question
// meaningful: "does THIS package hand out access to the database IT owns".
// Reaching a sub-repository matters, and is why the walk is transitive
// rather than a scan of one method set -- a handle that returns a typed
// repository has handed out that repository's exported surface too, so
// UserJournal.Offers().DB() escapes just as surely as UserJournal.DB().
//
// # What it cannot cover
//
// A handle smuggled inside an UNEXPORTED field of a returned struct, or
// behind a type from a third-party package, slips past. That is the limit
// of a reflection guard: it catches the accident -- and the accident is the
// realistic failure, a helper added under deadline -- not somebody
// determined to work around it.
//
// A violation is reported per ROUTE the walk takes, so two accessors that
// each return a pool are two lines and two things to delete. What is
// visited only once is a TYPE at a side: a handle reachable through the
// same intermediate type by two different paths is named by whichever
// route reached it first. That is what keeps the walk finite, and the
// first route is enough to act on -- the question being asked is pass or
// fail.
package dbboundary

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// rawHandles are the database/sql types that constitute raw access, named
// as an operator would describe them so a failure reads as a sentence.
var rawHandles = map[reflect.Type]string{
	reflect.TypeOf((*sql.DB)(nil)):   "a connection pool",
	reflect.TypeOf((*sql.Tx)(nil)):   "a transaction",
	reflect.TypeOf((*sql.Conn)(nil)): "a connection",
	reflect.TypeOf((*sql.Stmt)(nil)): "a prepared statement",
	reflect.TypeOf((*sql.Rows)(nil)): "an open result cursor",
	reflect.TypeOf((*sql.Row)(nil)):  "a single-row result",
}

// AssertNoRawAccess fails t once per way handle's exported surface yields a
// database handle, quoting invariant so the failure explains itself to
// somebody who has never read the test.
//
// handle is a typed nil of the repository being guarded, and invariant is
// the sentence the caller is protecting:
//
//	dbboundary.AssertNoRawAccess(t, (*Journal)(nil),
//		"every query against journal.db lives in internal/journal")
func AssertNoRawAccess(t testing.TB, handle any, invariant string) {
	t.Helper()
	for _, v := range violations(reflect.TypeOf(handle)) {
		t.Errorf("%s\n\tthis breaks the invariant that %s", v, invariant)
	}
}

// violations reports each way root's exported surface yields a database
// handle, sorted, one human-readable sentence each. An empty result is the
// proof: nothing this package exports can be turned into SQL of the
// caller's own.
func violations(root reflect.Type) []string {
	w := walker{
		pkgPath: declaringPackage(root),
		seen:    map[position]bool{},
	}
	w.walkType(root, typeLabel(root), handedOut)
	sort.Strings(w.found)
	return w.found
}

// side is which end of a call a value arrives from: handedOut positions are
// filled by the package under test, supplied ones by its caller. Only a
// handedOut database handle is a leak.
type side bool

const (
	handedOut side = true
	supplied  side = false
)

// position is a type reached at one side. Both are part of the key because
// the same type can legitimately appear on either -- a repository passed in
// and handed back -- and the two visits ask different questions.
type position struct {
	t    reflect.Type
	from side
}

type walker struct {
	pkgPath string
	seen    map[position]bool
	found   []string
}

// walkType covers one package-local type: its exported methods, its
// exported fields, and the promoted members of anything it embeds.
//
// Methods are walked on the handedOut side always, and on the supplied side
// only for an INTERFACE. That asymmetry is the whole point: the methods of
// a concrete type the caller constructed are this package's own code, so
// calling them proves nothing about the caller. An interface is the
// reverse -- the caller implements the methods and the package calls them,
// filling the arguments itself -- which makes an interface parameter an
// object-shaped callback, and the argument a handout.
func (w *walker) walkType(t reflect.Type, path string, from side) {
	// A struct reached by value is normalized to its pointer: a caller can
	// take the address of anything it was handed, so the pointer method set
	// is the surface that actually escaped.
	if t.Kind() == reflect.Struct {
		t = reflect.PointerTo(t)
	}
	p := position{t, from}
	if w.seen[p] {
		return
	}
	w.seen[p] = true

	if from == handedOut || t.Kind() == reflect.Interface {
		for i := 0; i < t.NumMethod(); i++ {
			m := t.Method(i)
			// Whoever owns the method fills its results and receives its
			// arguments, so the arguments belong to the other side -- the
			// same flip a plain func gets in inspect.
			for out := 0; out < m.Type.NumOut(); out++ {
				w.inspect(m.Type.Out(out), path+"."+m.Name+"()", from)
			}
			// In(0) is the receiver on a concrete type's method value, and
			// is the type we are already walking.
			for in := receiverArgs(t); in < m.Type.NumIn(); in++ {
				w.inspect(m.Type.In(in), path+"."+m.Name+"(...)", !from)
			}
		}
	}

	s := t
	if s.Kind() == reflect.Pointer {
		s = s.Elem()
	}
	if s.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < s.NumField(); i++ {
		f := s.Field(i)
		// An embedded unexported type is unspellable from outside, but Go
		// promotes its exported fields to this struct, so a caller reaches
		// them anyway. Descend without naming it, exactly as the caller
		// writes the promoted selector. (Promoted METHODS need no such
		// case: they are already in the outer type's method set.)
		if f.Anonymous && !f.IsExported() {
			w.inspect(f.Type, path, from)
			continue
		}
		if !f.IsExported() {
			continue
		}
		w.inspect(f.Type, path+"."+f.Name, from)
	}
}

// inspect decides what one reachable type means: a handle the package fills
// in is a violation, a container is unwrapped, a function flips the side,
// and a package-local type is walked in turn. Anything else -- a string, a
// time, a type from another package -- is a dead end for this question.
func (w *walker) inspect(t reflect.Type, path string, from side) {
	if handle, ok := rawHandles[t]; ok {
		if from == handedOut {
			w.found = append(w.found, fmt.Sprintf("%s hands out %s (%s)", path, handle, t))
		}
		return
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Chan:
		w.inspect(t.Elem(), path+"[]", from)
	case reflect.Map:
		w.inspect(t.Key(), path+"[key]", from)
		w.inspect(t.Elem(), path+"[]", from)
	case reflect.Func:
		// Whoever supplies the function receives its arguments and
		// supplies its results, so both roles swap for the arguments.
		for in := 0; in < t.NumIn(); in++ {
			w.inspect(t.In(in), path+"'s callback", !from)
		}
		for out := 0; out < t.NumOut(); out++ {
			w.inspect(t.Out(out), path+"()", from)
		}
	case reflect.Pointer:
		if w.local(t) {
			w.walkType(t, path, from)
			return
		}
		w.inspect(t.Elem(), path, from)
	case reflect.Struct, reflect.Interface:
		if w.local(t) {
			w.walkType(t, path, from)
		}
	}
}

// local reports whether t belongs to the package under test. A pointer is
// judged by what it points at, so *Offers counts as journal's own. An
// anonymous struct or interface has no package at all and counts too: it
// was written inline in this package's own signature, so its fields and
// methods are this package's surface.
func (w *walker) local(t reflect.Type) bool {
	pkg := declaringPackage(t)
	if pkg == "" {
		switch deref(t).Kind() {
		case reflect.Struct, reflect.Interface:
			return true
		}
		return false
	}
	return pkg == w.pkgPath
}

// receiverArgs is the number of leading parameters of a method value that
// are the receiver rather than arguments: one for a concrete type, none for
// an interface.
func receiverArgs(t reflect.Type) int {
	if t.Kind() == reflect.Interface {
		return 0
	}
	return 1
}

func deref(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

func declaringPackage(t reflect.Type) string { return deref(t).PkgPath() }

func typeLabel(t reflect.Type) string {
	if t.Kind() == reflect.Pointer {
		return "*" + deref(t).String()
	}
	return t.String()
}
