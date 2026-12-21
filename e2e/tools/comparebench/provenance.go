package main

import (
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
)

// Build is where the measured binary came from.
type Build struct {
	Binary    string `json:"binary"`
	SHA256    string `json:"sha256"`
	GoVersion string `json:"go_version"`
	Revision  string `json:"vcs_revision,omitempty"`
	Time      string `json:"vcs_time,omitempty"`
	Modified  bool   `json:"vcs_modified"`
	Tags      string `json:"tags,omitempty"`
	// Source is the checkout the bench built, empty for -bin, and its git
	// state, which a build from a worktree is not stamped with.
	Source         string `json:"source,omitempty"`
	SourceRevision string `json:"source_revision,omitempty"`
	SourceModified bool   `json:"source_modified,omitempty"`
	// Overlay names the hook overlaid from this checkout onto Source.
	Overlay string `json:"overlay,omitempty"`
}

// Label is a one-line summary of the build.
func (b Build) Label() string {
	rev, modified := b.Revision, b.Modified
	if rev == "" && b.SourceRevision != "" {
		rev, modified = b.SourceRevision+" (git, unstamped)", b.SourceModified
	}
	if rev == "" {
		rev = "unknown revision"
	}
	if modified {
		rev += "+modified"
	}
	s := rev + " " + b.GoVersion + " sha256 " + short(b.SHA256)
	if b.Tags != "" {
		s += " tags " + b.Tags
	}
	if b.Overlay != "" {
		s += " overlay " + b.Overlay
	}
	return s
}

func short(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func readBuild(bin string) (Build, error) {
	b := Build{Binary: bin}
	f, err := os.Open(bin)
	if err != nil {
		return b, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return b, err
	}
	b.SHA256 = hex.EncodeToString(h.Sum(nil))
	info, err := buildinfo.ReadFile(bin)
	if err != nil {
		return b, err
	}
	b.GoVersion = info.GoVersion
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Revision = s.Value
		case "vcs.time":
			b.Time = s.Value
		case "vcs.modified":
			b.Modified = s.Value == "true"
		case "-tags":
			b.Tags = s.Value
		}
	}
	return b, nil
}

// gitState reads a checkout's HEAD and whether it has uncommitted changes.
func gitState(dir string) (string, bool) {
	rev := output("git", "-C", dir, "rev-parse", "HEAD")
	if rev == "" {
		return "", false
	}
	return rev, output("git", "-C", dir, "status", "--porcelain") != ""
}

func (b Build) hasTag(tag string) bool {
	for _, t := range strings.Split(b.Tags, ",") {
		if t == tag {
			return true
		}
	}
	return false
}

// Machine is the host the runs measured, read best effort.
type Machine struct {
	OS          string `json:"os"`
	Arch        string `json:"arch"`
	Kernel      string `json:"kernel,omitempty"`
	CPU         string `json:"cpu,omitempty"`
	LogicalCPUs int    `json:"logical_cpus"`
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
}

func readMachine() Machine {
	m := Machine{OS: runtime.GOOS, Arch: runtime.GOARCH, LogicalCPUs: runtime.NumCPU()}
	m.Kernel = output("uname", "-sr")
	switch runtime.GOOS {
	case "darwin":
		m.CPU = output("sysctl", "-n", "machdep.cpu.brand_string")
		m.MemoryBytes, _ = strconv.ParseUint(output("sysctl", "-n", "hw.memsize"), 10, 64)
	case "linux":
		if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				k, v, ok := strings.Cut(line, ":")
				if ok && strings.TrimSpace(k) == "model name" {
					m.CPU = strings.TrimSpace(v)
					break
				}
			}
		}
		if m.CPU == "" {
			m.CPU = output("lscpu")
			for _, line := range strings.Split(m.CPU, "\n") {
				if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "Model name" {
					m.CPU = strings.TrimSpace(v)
					break
				}
			}
			if strings.Contains(m.CPU, "\n") {
				m.CPU = ""
			}
		}
		if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(raw), "\n") {
				if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
					kb, _ := strconv.ParseUint(f[1], 10, 64)
					m.MemoryBytes = kb * 1024
				}
			}
		}
	}
	if m.CPU == "-" {
		m.CPU = ""
	}
	return m
}

func output(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
