//go:build pprof

package main

// Built only with -tags pprof, for the perf host (e2e/tools/perfhost): `flip
// web` serves net/http/pprof on FLIP_PPROF_ADDR, so a load run can be
// profiled. Release builds never carry it, and flip web's own server never
// uses the default mux these handlers register on.

import (
	"net/http"
	_ "net/http/pprof"
	"os"
)

func init() {
	addr := os.Getenv("FLIP_PPROF_ADDR")
	if addr == "" || len(os.Args) < 2 || os.Args[1] != "web" {
		return
	}
	go func() { _ = http.ListenAndServe(addr, nil) }()
}
