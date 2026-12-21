package main

// report.go is how a running session talks to whoever launched it. There are
// two renderings of the same events -- the human walkthrough and the
// newline-delimited JSON an agent reads (-json) -- and both are driven from
// the same values (environment, hermetic.Message), so they cannot disagree
// about what happened.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/zachjustice/quality-flipping-algorithm/e2e/harness/hermetic"
)

// reporter receives what a session has to say, in order.
type reporter interface {
	// ready is called once, after the server answers.
	ready(environment) error
	// mail is called once per captured message; n counts from 1.
	mail(n int, msg hermetic.Message) error
	// serverOutput is new lines from the server and scorer processes.
	serverOutput(lines []string) error
	// exited is called when process, flip web or flip scorer, went away on
	// its own, with whatever the two printed that serverOutput has not yet
	// delivered.
	exited(process, remaining string) error
	// stopping is called on a clean, requested shutdown.
	stopping() error
}

// Every method returns its write error. A reporter whose consumer has gone
// away cannot report anything further, so the session stops rather than
// running on unobserved.

// humanReporter is the walkthrough an operator reads.
type humanReporter struct{ w io.Writer }

func (h humanReporter) ready(env environment) error {
	w := &stickyWriter{w: h.w}
	env.describe(w)
	return w.err
}

func (h humanReporter) mail(n int, msg hermetic.Message) error {
	w := &stickyWriter{w: h.w}
	writeMessage(w, n, msg)
	return w.err
}

// stickyWriter keeps the first write error and drops every write after it,
// so a multi-line rendering can write freely and be checked once.
type stickyWriter struct {
	w   io.Writer
	err error
}

func (s *stickyWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	var n int
	n, s.err = s.w.Write(p)
	return n, s.err
}

func (h humanReporter) serverOutput(lines []string) error {
	for _, line := range lines {
		if _, err := fmt.Fprintf(h.w, "  [server] %s\n", line); err != nil {
			return err
		}
	}
	return nil
}

func (h humanReporter) exited(process, remaining string) error {
	_, err := fmt.Fprintf(h.w, "\n%s exited.\n%s\n", process, remaining)
	return err
}

func (h humanReporter) stopping() error {
	_, err := fmt.Fprintf(h.w, "\nStopping.\n")
	return err
}

// jsonReporter writes one JSON object per line to out, each with an `event`
// discriminator. Every line is built in memory and handed to out in a single
// Write, so a consumer blocking on the first line sees it whole and never
// behind a partial write; out must be unbuffered (os.Stdout is).
//
// Nothing here is a second channel for secrets: the ready event is the
// environment value, which carries no deployment key or SMTP password, and
// a mail event carries only what the message itself carried.
//
// The server's own output is not an event. It goes, as plain text, to
// diagnostics (stderr in the CLI), keeping stdout machine-readable.
type jsonReporter struct {
	mu          sync.Mutex
	out         io.Writer
	diagnostics io.Writer
}

type readyEvent struct {
	Event string `json:"event"`
	environment
}

type mailEvent struct {
	Event string `json:"event"`
	N     int    `json:"n"`
	// At is when the capture relay accepted the message, not when this
	// event was written.
	At      string   `json:"at"`
	To      []string `json:"to"`
	Subject string   `json:"subject"`
	// Links is every delivered link, in message order; always an array, empty
	// for an advisory with none, so a consumer never parses a body.
	Links []string `json:"links"`
}

type stoppingEvent struct {
	Event string `json:"event"`
}

func (j *jsonReporter) emit(event any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	// URLs carry & and = that HTML escaping would turn into &.
	enc.SetEscapeHTML(false)
	if err := enc.Encode(event); err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	_, err := j.out.Write(buf.Bytes())
	return err
}

func (j *jsonReporter) ready(env environment) error {
	return j.emit(readyEvent{Event: "ready", environment: env})
}

func (j *jsonReporter) mail(n int, msg hermetic.Message) error {
	links := msg.Links()
	if links == nil {
		links = []string{}
	}
	to := msg.To
	if to == nil {
		to = []string{}
	}
	return j.emit(mailEvent{
		Event:   "mail",
		N:       n,
		At:      msg.Received.UTC().Format(time.RFC3339),
		To:      to,
		Subject: msg.Subject(),
		Links:   links,
	})
}

func (j *jsonReporter) serverOutput(lines []string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, line := range lines {
		if _, err := fmt.Fprintf(j.diagnostics, "[server] %s\n", line); err != nil {
			return err
		}
	}
	return nil
}

func (j *jsonReporter) exited(_, remaining string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if remaining = strings.TrimRight(remaining, "\n"); remaining == "" {
		return nil
	}
	_, err := fmt.Fprintf(j.diagnostics, "[server] %s\n", strings.ReplaceAll(remaining, "\n", "\n[server] "))
	return err
}

func (j *jsonReporter) stopping() error { return j.emit(stoppingEvent{Event: "stopping"}) }
