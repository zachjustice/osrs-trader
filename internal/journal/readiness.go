package journal

import (
	"context"
	"fmt"
)

// CheckReady reports whether the open pool still answers a read at
// SchemaVersion. It reads the schema stamp rather than any table, so it
// touches no Account's rows and takes no write lock; another process
// restamping or replacing the file under a running server fails it. The
// caller bounds it with ctx.
func (j *Journal) CheckReady(ctx context.Context) error {
	var version int
	if err := j.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("journal: readiness read: %w", err)
	}
	if version != SchemaVersion {
		return fmt.Errorf("journal: readiness: schema version %d, want %d", version, SchemaVersion)
	}
	return nil
}
