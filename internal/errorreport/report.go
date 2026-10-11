// Package errorreport relays browser failure reports to the hosted error
// tracker (ADR 0014). The browser posts to its own origin; this package
// decodes that post into a closed Report and builds the outgoing event from
// Report's fields alone, so nothing the browser or its request carried --
// cookies, headers, URLs, messages, storage -- has a path to the provider.
//
// A provider outage must never reach the person using the page. Submit only
// enqueues, a bounded queue drops rather than waits, and the one sender
// gives up after a short timeout and pauses while the provider rate-limits.
package errorreport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// Kind is how a failure reached the reporter: a React error boundary, an
// uncaught error event, or an unhandled promise rejection.
type Kind string

const (
	KindRender             Kind = "render"
	KindUncaught           Kind = "uncaught"
	KindUnhandledRejection Kind = "unhandled-rejection"
)

// ErrorTypes are the error names a Report may carry. A name is a closed
// value rather than a pattern because a thrown object's name is ordinary
// data an application can set; web/src/infrastructure/reporting.ts sends
// "Error" for anything outside this list and "NonError" for a thrown
// non-Error.
var ErrorTypes = map[string]bool{
	"Error": true, "NonError": true, "TypeError": true, "RangeError": true,
	"ReferenceError": true, "SyntaxError": true, "URIError": true,
	"EvalError": true, "AggregateError": true, "ApiError": true,
	"ZodError": true, "AbortError": true, "TimeoutError": true,
	"NotFoundError": true, "SecurityError": true, "QuotaExceededError": true,
	"InvalidStateError": true, "DataCloneError": true,
}

// MaxFrames bounds a Report's stack, innermost first.
const MaxFrames = 30

// MaxBodyBytes caps a browser post; a full Report is well under it.
const MaxBodyBytes = 8 << 10

// maxPosition bounds a frame's line and column. A minified bundle is one
// long line, so the column needs the room.
const maxPosition = 50_000_000

// assetFile is a Vite build asset's base name, as it appears under /assets/.
var assetFile = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,99}\.js$`)

// Frame is one stack position inside the application's own built assets.
// File is the asset's base name; the provider resolves it against the
// release's uploaded source maps.
type Frame struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

// Report is the whole of what a browser may say about a failure. It names no
// message: exception text routinely embeds the values being handled, while
// the type, route and symbolicated frames identify the failing code.
type Report struct {
	Kind   Kind    `json:"kind"`
	Route  string  `json:"route"`
	Type   string  `json:"type"`
	Frames []Frame `json:"frames"`
}

// ErrInvalid is every refusal Decode makes; its text is safe to return. A
// refusal caused by the body itself failing to read (an exceeded size cap,
// for one) also wraps that cause.
var ErrInvalid = errors.New("the report does not match the client error grammar")

// Decode reads exactly one Report from body, refusing unknown members,
// trailing data and any value outside the grammar. route reports whether
// a route identifier is one the application serves.
func Decode(body io.Reader, route func(string) bool) (Report, error) {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	var report Report
	if err := dec.Decode(&report); err != nil {
		return Report{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		if err == nil {
			return Report{}, ErrInvalid
		}
		return Report{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if err := report.validate(route); err != nil {
		return Report{}, err
	}
	return report, nil
}

func (r Report) validate(route func(string) bool) error {
	switch r.Kind {
	case KindRender, KindUncaught, KindUnhandledRejection:
	default:
		return ErrInvalid
	}
	if !route(r.Route) || !ErrorTypes[r.Type] || r.Frames == nil || len(r.Frames) > MaxFrames {
		return ErrInvalid
	}
	for _, f := range r.Frames {
		if !assetFile.MatchString(f.File) || strings.Contains(f.File, "..") ||
			f.Line < 1 || f.Line > maxPosition || f.Column < 1 || f.Column > maxPosition {
			return ErrInvalid
		}
	}
	return nil
}
