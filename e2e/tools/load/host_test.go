package main

import (
	"errors"
	"testing"
)

// TestDescribeHostReadsALinuxServerThroughItsRunner: the same probes describe
// a local host and one reached over SSH, so they must come only from the
// commands the runner answers.
func TestDescribeHostReadsALinuxServerThroughItsRunner(t *testing.T) {
	answers := map[string]string{
		"uname -s":                              "Linux\n",
		"uname -srvm":                           "Linux 6.8.0-45-generic #45-Ubuntu SMP x86_64\n",
		"cat /etc/os-release":                   "NAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n",
		"getconf _NPROCESSORS_ONLN":             "2\n",
		"cat /proc/cpuinfo":                     "processor\t: 0\nmodel name\t: DO-Regular\n",
		"cat /proc/meminfo":                     "MemTotal:        2014256 kB\nMemFree: 1 kB\n",
		"df -kP '/var/lib/flip/data'":           "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 50620216 1 1 1% /\n",
		"cat '/sys/block/vda/queue/rotational'": "0\n",
	}
	run := func(script string) (string, error) {
		if out, ok := answers[script]; ok {
			return out, nil
		}
		return "", errors.New("no such file")
	}
	got := describeHost(run, "/var/lib/flip/data")
	want := hostInfo{
		OS:     "Ubuntu 24.04.1 LTS (Linux 6.8.0-45-generic #45-Ubuntu SMP x86_64)",
		CPU:    "DO-Regular",
		Cores:  2,
		Memory: "1.9 GiB",
		Disk:   "/dev/vda1 on /, 48 GiB, non-rotational (SSD)",
	}
	if got != want {
		t.Errorf("describeHost =\n%+v, want\n%+v", got, want)
	}
}

func TestDescribeHostReportsWhatItCannotReach(t *testing.T) {
	got := describeHost(func(string) (string, error) { return "", errors.New("ssh: unreachable") }, "/")
	want := hostInfo{OS: "unknown", CPU: "unknown", Memory: "unknown", Disk: "unknown"}
	if got != want {
		t.Errorf("describeHost = %+v, want every field unknown", got)
	}
}
