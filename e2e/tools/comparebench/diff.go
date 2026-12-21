package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Difference is one changed value between two exports.
type Difference struct {
	Area      string `json:"area"`
	File      string `json:"file"`
	Path      string `json:"path"`
	Base      string `json:"base"`
	Candidate string `json:"candidate"`
}

func (d Difference) String() string {
	return fmt.Sprintf("%s %s: %s -> %s", d.File, d.Path, d.Base, d.Candidate)
}

// Areas a difference is reported under, in report order.
const (
	areaFiles     = "files"
	areaAdmission = "admission identities"
	areaDecisions = "Decisions"
	areaConserve  = "conservation"
	areaIntervals = "temporal intervals"
	areaTemporal  = "temporal blocks"
	areaReport    = "report"
	areaArm       = "arm results"
)

var areaOrder = []string{areaFiles, areaAdmission, areaDecisions, areaConserve, areaIntervals, areaTemporal, areaReport, areaArm}

// codeVersionPaths are the build's identity, not its result: provenance,
// printed beside the comparison but never a difference.
var codeVersionPaths = map[string]bool{
	"manifest.json:pins.code_version":            true,
	"comparison.json:manifest.pins.code_version": true,
}

// diffExports compares every JSON file under two export directories. A
// number differs when the relative difference exceeds tol, so 0 is exact.
func diffExports(base, candidate string, tol float64) ([]Difference, error) {
	files := map[string][2]bool{}
	for i, dir := range []string{base, candidate} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			seen := files[filepath.ToSlash(rel)]
			seen[i] = true
			files[filepath.ToSlash(rel)] = seen
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("neither %s nor %s holds an export", base, candidate)
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	var diffs []Difference
	for _, name := range names {
		seen := files[name]
		if !seen[0] || !seen[1] {
			d := Difference{Area: areaFiles, File: name, Path: "(file)", Base: "present", Candidate: "missing"}
			if !seen[0] {
				d.Base, d.Candidate = "missing", "present"
			}
			diffs = append(diffs, d)
			continue
		}
		var docs [2]any
		for i, dir := range []string{base, candidate} {
			raw, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&docs[i]); err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
			}
			if dec.Decode(new(json.RawMessage)) != io.EOF {
				return nil, fmt.Errorf("%s: trailing data", filepath.Join(dir, name))
			}
		}
		walk(name, "", docs[0], docs[1], tol, &diffs)
	}
	return diffs, nil
}

func walk(file, path string, a, b any, tol float64, out *[]Difference) {
	if codeVersionPaths[file+":"+path] {
		return
	}
	add := func(p string, x, y any) {
		*out = append(*out, Difference{Area: area(file, p), File: file, Path: p, Base: render(x), Candidate: render(y)})
	}
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			add(path, a, b)
			return
		}
		keys := make([]string, 0, len(x)+len(y))
		for k := range x {
			keys = append(keys, k)
		}
		for k := range y {
			if _, ok := x[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			p := k
			if path != "" {
				p = path + "." + k
			}
			xv, xok := x[k]
			yv, yok := y[k]
			switch {
			case !xok:
				add(p, "(absent)", yv)
			case !yok:
				add(p, xv, "(absent)")
			default:
				walk(file, p, xv, yv, tol, out)
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok {
			add(path, a, b)
			return
		}
		for i := range min(len(x), len(y)) {
			walk(file, fmt.Sprintf("%s[%d]", path, i), x[i], y[i], tol, out)
		}
		if len(x) != len(y) {
			add(path+".length", len(x), len(y))
		}
	case json.Number:
		y, ok := b.(json.Number)
		if !ok || !numbersEqual(x, y, tol) {
			add(path, a, b)
		}
	default:
		if a != b {
			add(path, a, b)
		}
	}
}

func numbersEqual(a, b json.Number, tol float64) bool {
	if a == b {
		return true
	}
	if tol == 0 {
		x, okX := new(big.Rat).SetString(string(a))
		y, okY := new(big.Rat).SetString(string(b))
		return okX && okY && x.Cmp(y) == 0
	}
	x, err1 := strconv.ParseFloat(string(a), 64)
	y, err2 := strconv.ParseFloat(string(b), 64)
	if err1 != nil || err2 != nil {
		return false
	}
	if x == y {
		return true
	}
	return tol > 0 && math.Abs(x-y) <= tol*math.Max(math.Abs(x), math.Abs(y))
}

// area files a difference by what it changes; admission identities first,
// since one changed hash explains the rest of its replay.
func area(file, path string) string {
	base := filepath.Base(file)
	switch {
	case strings.Contains(path, "admission") || strings.Contains(path, "universe_sha256"):
		return areaAdmission
	case base == "decisions.json":
		return areaDecisions
	case base == "conservation.json":
		return areaConserve
	case strings.HasPrefix(path, "temporal.") && (strings.Contains(path, ".sampling") || strings.Contains(path, ".concentration")):
		return areaIntervals
	case strings.HasPrefix(path, "temporal.") || strings.HasPrefix(path, "manifest.temporal") || strings.HasPrefix(path, "temporal["):
		return areaTemporal
	case base == "result.json":
		return areaArm
	}
	return areaReport
}

func render(v any) string {
	switch x := v.(type) {
	case string:
		return strconv.Quote(x)
	case map[string]any, []any:
		b, _ := json.Marshal(x)
		if len(b) > 80 {
			return string(b[:77]) + "..."
		}
		return string(b)
	}
	return fmt.Sprint(v)
}

// side is one benchmark result directory, or a bare export directory.
type side struct {
	dir, export string
	record      *Record
}

func loadSide(dir string) (side, error) {
	s := side{dir: dir, export: dir}
	raw, err := os.ReadFile(filepath.Join(dir, "bench.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	s.record = &Record{}
	if err := json.Unmarshal(raw, s.record); err != nil {
		return s, fmt.Errorf("%s: %w", filepath.Join(dir, "bench.json"), err)
	}
	s.export = filepath.Join(dir, "export")
	return s, nil
}

// codeVersion is the pinned manifest's code version, the build identity
// every export carries.
func (s side) codeVersion() string {
	var m struct {
		Pins struct {
			CodeVersion string `json:"code_version"`
		} `json:"pins"`
	}
	raw, err := os.ReadFile(filepath.Join(s.export, "manifest.json"))
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return "unknown"
	}
	return m.Pins.CodeVersion
}

// maxListed caps the differences printed per area; the counts are complete.
const maxListed = 10

// compareSides prints both builds and every difference between their
// exports, and reports whether the results are identical.
func compareSides(base, candidate string, tol float64, w io.Writer) (bool, error) {
	sides := [2]side{}
	for i, dir := range []string{base, candidate} {
		s, err := loadSide(dir)
		if err != nil {
			return false, err
		}
		sides[i] = s
	}
	for i, label := range []string{"base", "candidate"} {
		s := sides[i]
		fmt.Fprintf(w, "%-9s %s\n", label+":", s.dir)
		fmt.Fprintf(w, "  code version %s\n", s.codeVersion())
		if r := s.record; r != nil {
			fmt.Fprintf(w, "  build %s\n", r.Build.Label())
			fmt.Fprintf(w, "  workload %s on %s/%s, %d CPUs\n", r.Workload, r.Machine.OS, r.Machine.Arch, r.Machine.LogicalCPUs)
		}
	}
	if a, b := sides[0].record, sides[1].record; a != nil && b != nil && a.Workload != b.Workload {
		return false, fmt.Errorf("the sides ran different workloads, %s and %s, so their results do not compare", a.Workload, b.Workload)
	}
	diffs, err := diffExports(sides[0].export, sides[1].export, tol)
	if err != nil {
		return false, err
	}
	if len(diffs) == 0 {
		fmt.Fprintln(w, "results identical: report and every arm export match")
		return true, nil
	}
	byArea := map[string][]Difference{}
	for _, d := range diffs {
		byArea[d.Area] = append(byArea[d.Area], d)
	}
	fmt.Fprintf(w, "results differ: %d differences\n", len(diffs))
	for _, a := range areaOrder {
		ds := byArea[a]
		if len(ds) == 0 {
			continue
		}
		fmt.Fprintf(w, "%s: %d\n", a, len(ds))
		for i, d := range ds {
			if i == maxListed {
				fmt.Fprintf(w, "  ... %d more\n", len(ds)-maxListed)
				break
			}
			fmt.Fprintf(w, "  %s\n", d)
		}
	}
	return false, nil
}
