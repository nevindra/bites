package sqlitejobs

import (
	"context"
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/sqlite/sqlitetest"
)

// This test must run before any other of the package's binary makes a Queue, so it is the first
// test of the first file go test reads, and is not parallel: once New has run, the statements are
// declared for the rest of the binary.
func TestAProgramThatLinksThePackageButMakesNoQueuePassesCheckOnADatabaseWithoutTheTables(t *testing.T) {
	ctx := context.Background()
	pool := sqlitetest.Open(t)
	sqlitetest.Check(t, pool)
	if err := pool.Check(ctx); err != nil {
		t.Fatalf("Pool.Check of a program that made no Queue = %v", err)
	}
	// Once a Queue is made, its statements are declared and the same database fails the check.
	New(pool)
	if err := pool.Check(ctx); err == nil || !strings.Contains(err.Error(), "no such table: bites_jobs") || !strings.Contains(err.Error(), "sqlitejobs.go:") {
		t.Fatalf("Pool.Check after New on a database without the tables = %v; want the Queue's statements refused", err)
	}
}
