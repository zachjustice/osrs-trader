package main

// host.go describes the machine the measured server ran on, since the
// numbers mean something only on the declared hardware. Every probe is a
// shell command through a runner, so the same reads describe the local host
// and a remote one over SSH. Anything it cannot read is reported as unknown
// rather than guessed.

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"
)

type hostInfo struct {
	OS     string
	CPU    string
	Cores  int // 0 when unknown
	Memory string
	Disk   string
}

// runner runs one shell command on the measured server's host and returns
// its standard output.
type runner func(script string) (string, error)

func localRunner(script string) (string, error) {
	out, err := exec.Command("sh", "-c", script).Output()
	return string(out), err
}

func describeHost(run runner, dir string) hostInfo {
	h := hostInfo{OS: "unknown", CPU: "unknown", Memory: "unknown", Disk: "unknown"}
	if out, err := run("uname -srvm"); err == nil {
		h.OS = strings.TrimSpace(out)
	}
	if name := osRelease(run); name != "" {
		h.OS = name + " (" + h.OS + ")"
	}
	if out, err := run("getconf _NPROCESSORS_ONLN"); err == nil {
		h.Cores, _ = strconv.Atoi(strings.TrimSpace(out))
	}
	kernel, _ := run("uname -s")
	switch strings.TrimSpace(kernel) {
	case "Linux":
		if v := field(run, "cat /proc/cpuinfo", "model name"); v != "" {
			h.CPU = v
		}
		if v := field(run, "cat /proc/meminfo", "MemTotal"); v != "" {
			if kib, err := strconv.ParseInt(strings.Fields(v)[0], 10, 64); err == nil {
				h.Memory = fmt.Sprintf("%.1f GiB", float64(kib)/(1024*1024))
			}
		}
	case "Darwin":
		if out, err := run("sysctl -n machdep.cpu.brand_string"); err == nil {
			h.CPU = strings.TrimSpace(out)
		}
		if out, err := run("sysctl -n hw.memsize"); err == nil {
			if b, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil {
				h.Memory = fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
			}
		}
	}
	h.Disk = describeDisk(run, dir)
	return h
}

func osRelease(run runner) string {
	out, err := run("cat /etc/os-release")
	if err != nil {
		if out, err := run("sw_vers -productVersion"); err == nil {
			return "macOS " + strings.TrimSpace(out)
		}
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// field is the value of the first "key: value" line script prints.
func field(run runner, script, key string) string {
	out, err := run(script)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// describeDisk names the filesystem holding dir, its size, and on Linux
// whether its block device is rotational -- the "local SSD" the baseline
// declares.
func describeDisk(run runner, dir string) string {
	out, err := run("df -kP " + shellQuote(dir))
	if err != nil {
		return "unknown"
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 6 {
		return "unknown"
	}
	kib, _ := strconv.ParseInt(f[1], 10, 64)
	desc := fmt.Sprintf("%s on %s, %.0f GiB", f[0], f[5], float64(kib)/(1024*1024))
	if dev, ok := strings.CutPrefix(f[0], "/dev/"); ok {
		if r := rotational(run, dev); r != "" {
			desc += ", " + r
		}
	}
	return desc
}

// rotational reads a Linux block device's queue, which for a partition
// lives under its parent device; "" where there is no /sys/block.
func rotational(run runner, dev string) string {
	for d := dev; d != ""; d = strings.TrimRight(d[:len(d)-1], "p") {
		if out, err := run("cat " + shellQuote("/sys/block/"+d+"/queue/rotational")); err == nil {
			if strings.TrimSpace(out) == "0" {
				return "non-rotational (SSD)"
			}
			return "rotational"
		}
		if len(d) == 1 {
			break
		}
	}
	return ""
}

// shellQuote is s as one POSIX shell word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
