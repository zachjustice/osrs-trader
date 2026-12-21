// Command partialgen publishes a partial successor to a scored generation for
// the compiled-server health test. Run from the repository's root module.
package main

import (
	"fmt"
	"os"

	"github.com/zachjustice/quality-flipping-algorithm/internal/snapshot"
)

func main() {
	if len(os.Args) != 2 {
		panic("usage: partialgen <generation-directory>")
	}
	dir := os.Args[1]
	g, err := snapshot.LoadGeneration(dir)
	if err != nil {
		panic(err)
	}
	g.Number++
	g.StartedAtMs++
	g.CompletedAtMs++
	g.Snapshots = g.Snapshots[:len(g.Snapshots)-1]
	if err := snapshot.PublishGeneration(dir, g); err != nil {
		panic(err)
	}
	fmt.Printf("%d %d %d\n", g.Number, g.StartedAtMs, g.CompletedAtMs)
}
