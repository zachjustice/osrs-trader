package main

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/zachjustice/osrs-trader/internal/auth"
)

// readPassword is the only place a plaintext password is ever handled by
// this command, and the e2e suite structurally cannot check what it
// produced: e2e is a separate, hermetic module with no access to
// internal/auth, so it can observe the stored Argon2id hash but never
// verify a candidate against it. The delimiter, bound, and emptiness rules
// are therefore pinned here, at the only level that can see the bytes.

// samplePassword has no line ending and no surrounding space of its own, so
// a case can append exactly the delimiter it is testing and nothing else.
const samplePassword = "hunter2"

func TestReadPasswordFromAPipe(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"no delimiter at all":                  {samplePassword, samplePassword},
		"one trailing newline":                 {samplePassword + "\n", samplePassword},
		"a CRLF delimiter":                     {samplePassword + "\r\n", samplePassword},
		"only the last newline is a delimiter": {samplePassword + "\n\n", samplePassword + "\n"},
		// A "\r" is a delimiter only when a "\n" followed it. Trimming the
		// two independently would silently store a different password than
		// the operator supplied.
		"a bare trailing CR is content":               {samplePassword + "\r", samplePassword + "\r"},
		"a CR before a CR before a newline keeps one": {samplePassword + "\r\r\n", samplePassword + "\r"},
		// internal/auth's contract is that password bytes are used as given:
		// surrounding spaces are content, not whitespace to tidy away.
		"surrounding spaces survive":   {"  spaces matter  \n", "  spaces matter  "},
		"an embedded newline survives": {"two\nlines\n", "two\nlines"},
		"a NUL byte survives":          {"nul\x00byte\n", "nul\x00byte"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := readPassword(strings.NewReader(tc.in), io.Discard)
			if err != nil {
				t.Fatalf("readPassword(%q): %v", tc.in, err)
			}
			if string(got) != tc.want {
				t.Errorf("readPassword(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestReadPasswordAtTheSizeBound(t *testing.T) {
	atBound := strings.Repeat("a", auth.MaxPasswordBytes)

	t.Run("exactly the bound is accepted", func(t *testing.T) {
		got, err := readPassword(strings.NewReader(atBound), io.Discard)
		if err != nil {
			t.Fatalf("readPassword: %v", err)
		}
		if len(got) != auth.MaxPasswordBytes {
			t.Errorf("length = %d, want %d", len(got), auth.MaxPasswordBytes)
		}
	})

	// The reader is bounded at MaxPasswordBytes+1 bytes, so the delimiter
	// after a maximum-length password must still be read and stripped rather
	// than counted against the bound.
	t.Run("the bound plus a delimiter is accepted", func(t *testing.T) {
		got, err := readPassword(strings.NewReader(atBound+"\n"), io.Discard)
		if err != nil {
			t.Fatalf("readPassword: %v", err)
		}
		if string(got) != atBound {
			t.Errorf("length = %d, want %d with the delimiter stripped", len(got), auth.MaxPasswordBytes)
		}
	})

	// Over the bound must be DETECTED, never silently truncated into a
	// shorter password that would then work.
	t.Run("one byte over the bound is refused", func(t *testing.T) {
		_, err := readPassword(strings.NewReader(strings.Repeat("a", auth.MaxPasswordBytes+1)), io.Discard)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "maximum") {
			t.Errorf("error = %q, want it to name the maximum", err)
		}
	})
}

func TestReadPasswordRefusesAnEmptyPassword(t *testing.T) {
	for name, in := range map[string]string{
		"no input at all": "",
		"only a newline":  "\n",
		"only a CRLF":     "\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := readPassword(strings.NewReader(in), io.Discard)
			if err == nil {
				t.Fatalf("readPassword(%q) accepted an empty password", in)
			}
			if !strings.Contains(err.Error(), "empty password") {
				t.Errorf("error = %q, want the empty-password refusal", err)
			}
		})
	}
}

// TestReadPasswordDoesNotPromptOnANonTerminal pins the branch choice itself:
// an in-memory reader must take the pipe path, so the harness (and any
// script) never sees a prompt on stderr it did not ask for.
func TestReadPasswordDoesNotPromptOnANonTerminal(t *testing.T) {
	var prompt bytes.Buffer
	if _, err := readPassword(strings.NewReader(samplePassword+"\n"), &prompt); err != nil {
		t.Fatalf("readPassword: %v", err)
	}
	if prompt.Len() != 0 {
		t.Errorf("prompt = %q, want nothing written to a non-terminal", prompt.String())
	}
}

// TestTerminalFDRejectsNonTerminals covers the classification readPassword
// branches on. A regular file is an *os.File that is NOT a terminal, which
// is the case a naive `in.(*os.File)` check would get wrong.
func TestTerminalFDRejectsNonTerminals(t *testing.T) {
	if _, ok := terminalFD(strings.NewReader("")); ok {
		t.Error("a strings.Reader was classified as a terminal")
	}
	f, err := os.CreateTemp(t.TempDir(), "password")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	defer f.Close()
	if _, ok := terminalFD(f); ok {
		t.Error("a regular file was classified as a terminal")
	}
}
