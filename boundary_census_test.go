package bites_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The census of the boundary table (issue #215): every number a settings struct states has a row
// that holds it, or a reason it has none. A field added to any of them fails the test below until
// it has one of the two. A key is the package's folder ("bites" for the root), the struct and the
// field.

// boundaryRows names the test file that holds a field at its number and one past it.
var boundaryRows = map[string]string{
	"bites.Compression.MinSize":                        "limits_boundary_test.go",
	"bites.Limits.BodyTimeout":                         "limits_boundary_time_test.go",
	"bites.Limits.HandlerTimeout":                      "limits_boundary_time_test.go",
	"bites.Limits.HandshakeTimeout":                    "limits_boundary_time_test.go",
	"bites.Limits.HeadTimeout":                         "limits_boundary_time_test.go",
	"bites.Limits.HeartbeatInterval":                   "limits_boundary_ws_test.go",
	"bites.Limits.IdleTimeout":                         "limits_boundary_time_test.go",
	"bites.Limits.MaxBody":                             "limits_boundary_test.go",
	"bites.Limits.MaxConns":                            "limits_boundary_test.go",
	"bites.Limits.MaxDepth":                            "limits_boundary_test.go",
	"bites.Limits.MaxFieldBytes":                       "limits_boundary_test.go",
	"bites.Limits.MaxFields":                           "limits_boundary_test.go",
	"bites.Limits.MaxFormBytes":                        "limits_boundary_test.go",
	"bites.Limits.MaxHead":                             "limits_boundary_test.go",
	"bites.Limits.MaxMessage":                          "limits_boundary_ws_test.go",
	"bites.Limits.MaxRefusedDrain":                     "limits_boundary_test.go",
	"bites.Limits.MaxSocketsPerAddr":                   "limits_boundary_ws_test.go",
	"bites.Limits.MessageTimeout":                      "limits_boundary_ws_test.go",
	"bites.Limits.MissedPongs":                         "limits_boundary_ws_test.go",
	"bites.Limits.ReassemblyBudget":                    "limits_boundary_ws_test.go",
	"bites.Limits.SendBudget":                          "limits_boundary_ws_test.go",
	"bites.Limits.SendQueue":                           "limits_boundary_ws_test.go",
	"bites.Limits.UploadMemory":                        "limits_boundary_test.go",
	"bites.Limits.UploadRetryAfter":                    "limits_boundary_test.go",
	"bites.Limits.WriteTimeout":                        "limits_boundary_time_test.go",
	"bites.Options.ShutdownDelay":                      "limits_boundary_time_test.go",
	"bites.Options.ShutdownGrace":                      "limits_boundary_time_test.go",
	"bites.Static.MaxAge":                              "limits_boundary_test.go",
	"bites.WebSocketCompression.MinSize":               "limits_boundary_test.go",
	"cache.MemoryOptions.MaxBytes":                     "cache/boundary_test.go",
	"cache.MemoryOptions.MaxEntries":                   "cache/boundary_test.go",
	"cache.Options.ComputeTimeout":                     "cache/boundary_test.go",
	"cache.Options.MaxKeyBytes":                        "cache/cachetest/boundary.go",
	"cache.Options.MaxValueBytes":                      "cache/cachetest/boundary.go",
	"httpclient.Options.MaxIdleConnsPerHost":           "httpclient/boundary_internal_test.go",
	"httpclient.Options.MaxResponseBody":               "httpclient/boundary_test.go",
	"httpclient.Options.Timeout":                       "httpclient/boundary_test.go",
	"httpclient.Retry.BaseDelay":                       "httpclient/boundary_test.go",
	"httpclient.Retry.MaxAttempts":                     "httpclient/boundary_test.go",
	"httpclient.Retry.MaxDelay":                        "httpclient/boundary_test.go",
	"idempotency.Options.InFlight":                     "bitetest/idempotency_boundary.go",
	"idempotency.Options.MaxAnswer":                    "bitetest/idempotency_boundary.go",
	"idempotency.Options.MaxBytes":                     "idempotency/boundary_test.go",
	"idempotency.Options.MaxKeyLength":                 "bitetest/idempotency_boundary.go",
	"idempotency.Options.MaxKeys":                      "idempotency/boundary_test.go",
	"idempotency.Options.TTL":                          "bitetest/idempotency_boundary.go",
	"jwt.Config.Leeway":                                "jwt/boundary_test.go",
	"jwt.Config.MaxSize":                               "jwt/boundary_test.go",
	"jwt.JWKSOptions.MaxAge":                           "jwt/boundary_test.go",
	"jwt.JWKSOptions.MaxSize":                          "jwt/boundary_test.go",
	"jwt.JWKSOptions.MinRefresh":                       "jwt/boundary_test.go",
	"limit.ConcurrencyOptions.Backlog":                 "limit/boundary_test.go",
	"limit.ConcurrencyOptions.Limit":                   "limit/boundary_test.go",
	"limit.ConcurrencyOptions.MaxWait":                 "limit/boundary_test.go",
	"limit.RateOptions.Burst":                          "limit/boundary_test.go",
	"limit.RateOptions.Limit":                          "limit/boundary_test.go",
	"limit.RateOptions.MaxKeys":                        "limit/boundary_internal_test.go",
	"limit.RateOptions.Period":                         "limit/boundary_test.go",
	"middleware.CORSOptions.MaxAge":                    "middleware/boundary_test.go",
	"middleware.SecurityHeadersOptions.HSTSMaxAge":     "middleware/boundary_test.go",
	"modules/grpcbites.Options.MaxConcurrentStreams":   "modules/grpcbites/boundary_test.go",
	"modules/grpcbites.Options.MaxHeaderListSize":      "modules/grpcbites/boundary_test.go",
	"modules/grpcbites.Options.MaxRecvMsgSize":         "modules/grpcbites/boundary_test.go",
	"modules/grpcbites.Options.MaxSendMsgSize":         "modules/grpcbites/boundary_test.go",
	"modules/pg.Options.MaxConns":                      "modules/pg/boundary_test.go",
	"modules/pg/jobs.EnqueueOptions.Delay":             "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.EnqueueOptions.MaxAttempts":       "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.EnqueueOptions.Priority":          "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.KindOptions.MaxAttempts":          "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.KindOptions.MaxRunningPerKey":     "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.KindOptions.Timeout":              "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.ListOptions.Limit":                "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.Options.KeepCompleted":            "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.Options.KeepFailed":               "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.Options.Lease":                    "modules/pg/jobs/twin_test.go",
	"modules/pg/jobs.Options.PollEvery":                "modules/pg/jobs/twin_test.go",
	"modules/redis/broker.Options.MaxPayload":          "modules/redis/broker/boundary_test.go",
	"modules/sqlite/jobs.EnqueueOptions.Delay":         "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.EnqueueOptions.MaxAttempts":   "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.EnqueueOptions.Priority":      "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.KindOptions.MaxAttempts":      "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.KindOptions.MaxRunningPerKey": "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.KindOptions.Timeout":          "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.ListOptions.Limit":            "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.Options.KeepCompleted":        "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.Options.KeepFailed":           "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.Options.Lease":                "modules/sqlite/jobs/twin_test.go",
	"modules/sqlite/jobs.Options.PollEvery":            "modules/sqlite/jobs/twin_test.go",
	"observe.MetricsOptions.MaxSeries":                 "observe/boundary_internal_test.go",
	"realtime.TopicsOptions.MaxKeys":                   "realtime/boundary_test.go",
	"realtime.TopicsOptions.MaxKeysPerSocket":          "realtime/boundary_test.go",
	"realtime.TopicsOptions.MaxPayload":                "realtime/boundary_test.go",
	"session.SessionOptions.MaxAge":                    "session/boundary_test.go",
	"session.SessionOptions.MaxLifetime":               "session/boundary_test.go",
	"session.SessionOptions.RefreshAfter":              "session/boundary_test.go",
	"storage.ListOptions.Limit":                        "storage/boundary_test.go",
	"storage.LocalOptions.MaxSize":                     "storage/boundary_test.go",
	"storage.MemoryOptions.MaxSize":                    "storage/boundary_test.go",
	"storage.PutOptions.Size":                          "storage/boundary_test.go",
	"storage.S3Options.MaxSize":                        "storage/boundary_test.go",
}

// boundaryExempt is why a field has no such row.
var boundaryExempt = map[string]string{
	"bites.Options.ComponentTimeout":              "a wait on the machine's clock: service_test.go holds a check that outlives it and one that ignores it",
	"bites.Options.WebSocketCloseSpread":          "the ceiling of a random delay, so no one value is at or past it: websocket_test.go holds what Shutdown logs of it",
	"httpclient.Options.DialTimeout":              "the dialer's own, on the machine's clock: httpclient/transport_internal_test.go holds that it reaches the Transport",
	"modules/grpcbites.Options.ConnectionTimeout": "grpc-go's own timers on the machine's clock: New hands them on, and no app clock reaches them",
	"modules/grpcbites.Options.KeepaliveMinTime":  "grpc-go's own timers on the machine's clock: New hands them on, and no app clock reaches them",
	"modules/grpcbites.Options.MaxConnectionIdle": "grpc-go's own timers on the machine's clock: New hands them on, and no app clock reaches them",
	"modules/grpcbites.Options.MaxConns":          "TestMaxSendMsgSizeAndMaxConnsAreEnforced holds one connection and the one past it",
	"modules/natsbroker.Options.KeepAlive":        "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/natsbroker.Options.MaxBackoff":       "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/natsbroker.Options.MinBackoff":       "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/natsbroker.Options.PublishTimeout":   "a wait on the server's clock, not a count: TestAPublishToAServerThatStopsReadingReturnsAtPublishTimeoutForEveryCaller in modules/natsbroker/natsbroker_test.go holds that a Publish returns at it",
	"modules/pg.Options.AcquireTimeout":           "times Postgres or pgx keeps on their own clocks: modules/pg/open_test.go and pg_test.go hold the default, the URL's own and what a wait that ends answers",
	"modules/pg.Options.ConnectTimeout":           "times Postgres or pgx keeps on their own clocks: modules/pg/open_test.go and pg_test.go hold the default, the URL's own and what a wait that ends answers",
	"modules/pg.Options.IdleInTransactionTimeout": "times Postgres or pgx keeps on their own clocks: modules/pg/open_test.go and pg_test.go hold the default, the URL's own and what a wait that ends answers",
	"modules/pg.Options.SlowQuery":                "a threshold on a measured time, which no test can hit exactly: modules/pg/observe_test.go holds both sides",
	"modules/pg.Options.StatementTimeout":         "times Postgres or pgx keeps on their own clocks: modules/pg/open_test.go and pg_test.go hold the default, the URL's own and what a wait that ends answers",
	"modules/pg/cache.Options.SweepEvery":         "a period, with no number one past it: the tests of the package hold that Run sweeps each period and that New refuses a negative one",
	"modules/pg/idempotency.Options.SweepEvery":   "a period, with no number one past it: the tests of the package hold that Run sweeps each period and that New refuses a negative one",
	"modules/pg/jobs.Options.StopWait":            "a wait, not a count: twin_test.go refuses a negative one and holds what a job that outlives it leaves",
	"modules/pg/notify.Options.KeepAlive":         "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/pg/notify.Options.MaxBackoff":        "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/pg/notify.Options.MinBackoff":        "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/pg/notify.Options.PublishTimeout":    "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/pg/ratelimit.Options.SweepEvery":     "a period, with no number one past it: the tests of the package hold that Run sweeps each period and that New refuses a negative one",
	"modules/pg/session.Options.SweepEvery":       "a period, with no number one past it: the tests of the package hold that Run sweeps each period and that New refuses a negative one",
	"modules/redis/broker.Options.KeepAlive":      "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/redis/broker.Options.MaxBackoff":     "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/redis/broker.Options.MinBackoff":     "a time of the connection to the server, not a limit on what an application sends: the package's tests hold it",
	"modules/redis/broker.Options.PublishTimeout": "a wait on the server's clock, not a count: TestAPublishOnAServerThatStopsAnsweringReturnsAtPublishTimeoutWithoutContextTimeoutEnabledToo in modules/redis/broker/broker_test.go holds that a Publish returns at it",
	"modules/sqlite.Options.BusyTimeout":          "SQLite's own wait on its own clock: modules/sqlite/pool_test.go holds what a wait that ends answers",
	"modules/sqlite.Options.MaxConns":             "the readers beside SQLite's one writer: modules/sqlite/pool_test.go and open_test.go hold it",
	"modules/sqlite.Options.SlowQuery":            "a threshold on a measured time, which no test can hit exactly: modules/sqlite/observe_test.go holds both sides",
	"modules/sqlite/jobs.Options.StopWait":        "a wait, not a count: twin_test.go refuses a negative one and holds what a job that outlives it leaves",
	"modules/sqlite/session.Options.SweepEvery":   "a period, with no number one past it: the tests of the package hold that Run sweeps each period and that New refuses a negative one",
	"storage.PutURL.Expires":                      "the bounds of a presigned URL, which storagetest.TestStore holds on every disk that signs one",
	"storage.PutURL.Size":                         "the bounds of a presigned URL, which storagetest.TestStore holds on every disk that signs one",
	"storage/storagetest.Options.MaxSize":         "a setting of the suite itself, the MaxSize the disk under test was made with",
}

// boundaryNumbers lists the exported numeric fields of the exported settings structs under this
// folder: those named Options, Limits or Config, and the few settings with another name.
func boundaryNumbers(t *testing.T) []string {
	t.Helper()
	settings := func(name string) bool {
		if strings.HasSuffix(name, "Options") || strings.HasSuffix(name, "Limits") || strings.HasSuffix(name, "Config") {
			return true
		}
		return slices.Contains([]string{"Retry", "Compression", "WebSocketCompression", "Static", "PutURL"}, name)
	}
	numeric := []string{"int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "time.Duration"}
	var found []string
	err := filepath.WalkDir(".", func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); file != "." && (strings.HasPrefix(n, ".") || slices.Contains([]string{"internal", "testdata", "docs", "specs", "examples", "bench"}, n)) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkg := path.Dir(filepath.ToSlash(file))
		if pkg == "." {
			pkg = "bites"
		}
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok || !spec.Name.IsExported() || !settings(spec.Name.Name) {
				return true
			}
			st, ok := spec.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				kind := ""
				switch e := field.Type.(type) {
				case *ast.Ident:
					kind = e.Name
				case *ast.SelectorExpr:
					if x, ok := e.X.(*ast.Ident); ok {
						kind = x.Name + "." + e.Sel.Name
					}
				}
				for _, name := range field.Names {
					if name.IsExported() && slices.Contains(numeric, kind) {
						found = append(found, pkg+"."+spec.Name.Name+"."+name.Name)
					}
				}
			}
			return false
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// ADR 0033: the table is a build step. A limit that no row holds is one a change can stop keeping
// with every test green.
func TestEveryFieldOfOptionsAndLimitsHasARowOrAReason(t *testing.T) {
	found := boundaryNumbers(t)
	if !slices.Contains(found, "bites.Limits.MaxBody") {
		t.Fatalf("the census did not find Limits.MaxBody among %d fields, so it reads nothing", len(found))
	}
	for _, field := range found {
		file, row := boundaryRows[field]
		_, exempt := boundaryExempt[field]
		switch {
		case row && exempt:
			t.Errorf("%s has a row in %s and a reason for having none: keep one", field, file)
		case !row && !exempt:
			t.Errorf("%s has no row and no reason: write a row that holds it at its number and one past it and name the file in boundaryRows, or say in boundaryExempt why it has none", field)
		case row:
			src, err := os.ReadFile(file)
			if err != nil {
				t.Errorf("%s: its rows are said to be in %s: %v", field, file, err)
			} else if name := field[strings.LastIndexByte(field, '.')+1:]; !strings.Contains(string(src), name) {
				t.Errorf("%s: %s, which is said to hold its rows, does not name %s", field, file, name)
			}
		}
	}
	// A module is not part of a copy of the core module, so its entries are only held where it is.
	_, noModules := os.Stat("modules")
	for _, table := range []map[string]string{boundaryRows, boundaryExempt} {
		for field := range table {
			if !slices.Contains(found, field) && !(noModules != nil && strings.HasPrefix(field, "modules/")) {
				t.Errorf("%s is in the census and is no numeric field of a settings struct: drop it", field)
			}
		}
	}
}
