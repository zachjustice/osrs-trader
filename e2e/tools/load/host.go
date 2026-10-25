package main

// host.go describes the machine a run measured, since the numbers mean
// something only on the declared hardware. Anything it cannot read is
// reported as unknown rather than guessed.

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type hostInfo struct {
	OS     string
	CPU    string
	Cores  int
	Memory string
	Disk   string
}

func describeHost(dir string) hostInfo {
	h := hostInfo{OS: runtime.GOOS + "/" + runtime.GOARCH, CPU: "unknown", Cores: runtime.NumCPU(), Memory: "unknown", Disk: "unknown"}
	if out, err := exec.Command("uname", "-srvm").Output(); err == nil {
		h.OS = strings.TrimSpace(string(out))
	}
	if name := osRelease(); name != "" {
		h.OS = name + " (" + h.OS + ")"
	}
	switch runtime.GOOS {
	case "linux":
		if v := procField("/proc/cpuinfo", "model name"); v != "" {
			h.CPU = v
		}
		if v := procField("/proc/meminfo", "MemTotal"); v != "" {
			if kib, err := strconv.ParseInt(strings.Fields(v)[0], 10, 64); err == nil {
				h.Memory = fmt.Sprintf("%.1f GiB", float64(kib)/(1024*1024))
			}
		}
	case "darwin":
		if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
			h.CPU = strings.TrimSpace(string(out))
		}
		if out, err := exec.Command("sysctl", "-n", "hw.memsize").Output(); err == nil {
			if b, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); err == nil {
				h.Memory = fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
			}
		}
	}
	h.Disk = describeDisk(dir)
	return h
}

func osRelease() string {
	f, err := os.Open("/etc/os-release")
	if err != nil {
		if out, err := exec.Command("sw_vers", "-productVersion").Output(); err == nil {
			return "macOS " + strings.TrimSpace(string(out))
		}
		return ""
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if v, ok := strings.CutPrefix(s.Text(), "PRETTY_NAME="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

func procField(path, key string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	for s.Scan() {
		if k, v, ok := strings.Cut(s.Text(), ":"); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// describeDisk names the filesystem holding dir, its size, and on Linux
// whether its block device is rotational -- the "local SSD" the baseline
// declares.
func describeDisk(dir string) string {
	out, err := exec.Command("df", "-kP", dir).Output()
	if err != nil {
		return "unknown"
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(f) < 6 {
		return "unknown"
	}
	kib, _ := strconv.ParseInt(f[1], 10, 64)
	desc := fmt.Sprintf("%s on %s, %.0f GiB", f[0], f[5], float64(kib)/(1024*1024))
	if runtime.GOOS == "linux" && strings.HasPrefix(f[0], "/dev/") {
		desc += ", " + rotational(filepath.Base(f[0]))
	}
	return desc
}

func rotational(dev string) string {
	// A partition's queue lives under its parent device.
	for d := dev; d != ""; d = strings.TrimRight(d[:len(d)-1], "p") {
		if b, err := os.ReadFile("/sys/block/" + d + "/queue/rotational"); err == nil {
			if strings.TrimSpace(string(b)) == "0" {
				return "non-rotational (SSD)"
			}
			return "rotational"
		}
		if len(d) == 1 {
			break
		}
	}
	return "rotational: unknown"
}
