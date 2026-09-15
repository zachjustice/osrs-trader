// Package dbboundary turns "no raw database access escapes a repository
// package" from a review convention into a test that fails.
//
// Two packages in this tree own SQL: internal/journal owns journal.db and
// internal/store owns market.db. Everything the rest of the program is
// promised about those files -- that every personal row is reached through
// an Account-scoped handle, that the market cache stays re-derivable,
// that the schema has exactly one author -- holds only while no caller can
// obtain a *sql.DB, *sql.Tx, *sql.Conn, *sql.Stmt or *sql.Rows of its own.
// A single accessor handing one out reduces all of it to a convention: the
// caller may then write whatever SQL it likes, against whatever owner it
// likes, and nothing in the type system notices.
//
// Violations walks the exported surface reachable from a root type and
// reports each way one of those handles escapes. The walk is by REFLECTION
// rather than by grepping the tree for a named accessor, so it survives
// renames, needs no allow-list of blessed call sites, and covers an
// accessor nobody has thought of yet.
//
// # What the walk covers
//
// From the root type it follows, transitively:
//
//   - exported methods, through every result they return;
//   - exported struct fields;
//   - the element and key types of returned pointers, slices, arrays, maps
//     and channels, and the results of returned functions.
//
// It recurses only into types declared in the root's own package, which is
// what keeps the walk finite and the question meaningful: "does THIS
// package hand out access to the database IT owns". Reaching a sub-
// repository matters, and is why the walk is transitive rather than a scan
// of one method set -- a handle that returns a typed repository has handed
// out that repository's exported surface too, so
// UserJournal.Offers().DB() escapes just as surely as UserJournal.DB().
//
// # What it cannot cover
//
// A handle smuggled inside an UNEXPORTED field of a returned struct, or
// behind a type from a third-party package, slips past. That is the limit
// of a reflection guard: it catches the accident -- and the accident is the
// realistic failure, a helper added under deadline -- not somebody
// determined to work around it.
package dbboundary

import (
	"database/sql"
	"fmt"
	"reflect"
	"sort"
)

// rawHandles are the database/sql types that constitute raw access, named
// as an operator would describe them so a failure reads as a sentence.
var rawHandles = map[reflect.Type]string{
	reflect.TypeOf((*sql.DB)(nil)):   "a connection pool",
	reflect.TypeOf((*sql.Tx)(nil)):   "a transaction",
	reflect.TypeOf((*sql.Conn)(nil)): "a connection",
	reflect.TypeOf((*sql.Stmt)(nil)): "a prepared statement",
	reflect.TypeOf((*sql.Rows)(nil)): "an open result cursor",
}

// Violations reports every path from root's exported surface to a raw
// database handle, sorted, one human-readable sentence each. An empty
// result is the proof: nothing this package exports can be turned into SQL
// of the caller's own.
//
// root is normally a pointer type, as method sets usually are:
//
//	dbboundary.Violations(reflect.TypeOf((*journal.Journal)(nil)))
func Violations(root reflect.Type) []string {
	w := walker{
		pkgPath: declaringPackage(root),
		seen:    map[reflect.Type]bool{},
	}
	w.walkType(root, typeLabel(root))
	sort.Strings(w.found)
	return w.found
}

type walker struct {
	pkgPath string
	seen    map[reflect.Type]bool
	found   []string
}

// walkType covers one package-local type: its exported methods and, if it
// is a struct, its exported fields.
func (w *walker) walkType(t reflect.Type, path string) {
	// A struct reached by value is normalized to its pointer: a caller can
	// take the address of anything it was handed, so the pointer method set
	// is the surface that actually escaped.
	if t.Kind() == reflect.Struct {
		t = reflect.PointerTo(t)
	}
	if w.seen[t] {
		return
	}
	w.seen[t] = true

	for i := 0; i < t.NumMethod(); i++ {
		m := t.Method(i)
		for out := 0; out < m.Type.NumOut(); out++ {
			w.inspect(m.Type.Out(out), path+"."+m.Name+"()")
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
		if !f.IsExported() {
			continue
		}
		w.inspect(f.Type, path+"."+f.Name)
	}
}

// inspect decides what one reachable type means: a raw handle is a
// violation, a container is unwrapped, and a package-local type is walked
// in turn. Anything else -- a string, a time, a type from another package
// -- is a dead end for this question.
func (w *walker) inspect(t reflect.Type, path string) {
	if handle, ok := rawHandles[t]; ok {
		w.found = append(w.found, fmt.Sprintf("%s hands out %s (%s)", path, handle, t))
		return
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Chan:
		w.inspect(t.Elem(), path+"[]")
	case reflect.Map:
		w.inspect(t.Key(), path+"[key]")
		w.inspect(t.Elem(), path+"[]")
	case reflect.Func:
		for out := 0; out < t.NumOut(); out++ {
			w.inspect(t.Out(out), path+"()")
		}
	case reflect.Pointer:
		if w.local(t) {
			w.walkType(t, path)
			return
		}
		w.inspect(t.Elem(), path)
	case reflect.Struct, reflect.Interface:
		if w.local(t) {
			w.walkType(t, path)
		}
	}
}

// local reports whether t is declared in the package under test. A pointer
// is judged by what it points at, so *Offers counts as journal's own.
func (w *walker) local(t reflect.Type) bool {
	return declaringPackage(t) == w.pkgPath
}

func declaringPackage(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath()
}

func typeLabel(t reflect.Type) string {
	star := ""
	for t.Kind() == reflect.Pointer {
		star = "*"
		t = t.Elem()
	}
	return star + t.String()
}
