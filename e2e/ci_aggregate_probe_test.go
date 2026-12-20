package e2e

import "testing"

// Only the CLI shard selects this temporary verification test.
func TestAggregateProbeFailsOnlyCLIShard(t *testing.T) {
	t.Fatal("intentional selected e2e failure for #752")
}
