//go:build pprof

package main

// Built only with -tags pprof, for e2e/tools/comparebench: any command that
// returns normally writes a CPU profile to FLIP_CPUPROFILE, a heap profile
// to FLIP_MEMPROFILE and its runtime.MemStats totals as JSON to
// FLIP_MEMSTATS. A command that exits through os.Exit writes none of them.
// The file stands alone so the bench can overlay it onto an older revision.

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"

	"github.com/spf13/cobra"
)

func init() {
	cpu, heap, stats := os.Getenv("FLIP_CPUPROFILE"), os.Getenv("FLIP_MEMPROFILE"), os.Getenv("FLIP_MEMSTATS")
	if cpu == "" && heap == "" && stats == "" {
		return
	}
	fail := func(err error) {
		fmt.Fprintf(os.Stderr, "pprof: %v\n", err)
		os.Exit(1)
	}
	var cpuFile *os.File
	if cpu != "" {
		f, err := os.Create(cpu)
		if err != nil {
			fail(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			fail(err)
		}
		cpuFile = f
	}
	cobra.OnFinalize(func() {
		if cpuFile != nil {
			pprof.StopCPUProfile()
			if err := cpuFile.Close(); err != nil {
				fail(err)
			}
		}
		if heap != "" {
			f, err := os.Create(heap)
			if err != nil {
				fail(err)
			}
			// allocs is the heap profile with alloc_space as its default
			// view: everything allocated over the run, not only what is live.
			if err := pprof.Lookup("allocs").WriteTo(f, 0); err != nil {
				fail(err)
			}
			if err := f.Close(); err != nil {
				fail(err)
			}
		}
		if stats != "" {
			var m runtime.MemStats
			runtime.ReadMemStats(&m)
			b, err := json.Marshal(map[string]uint64{
				"total_alloc_bytes": m.TotalAlloc,
				"mallocs":           m.Mallocs,
				"frees":             m.Frees,
				"heap_sys_bytes":    m.HeapSys,
				"sys_bytes":         m.Sys,
				"num_gc":            uint64(m.NumGC),
				"pause_total_ns":    m.PauseTotalNs,
			})
			if err == nil {
				err = os.WriteFile(stats, append(b, '\n'), 0o644)
			}
			if err != nil {
				fail(err)
			}
		}
	})
}
