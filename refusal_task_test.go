package bites_test

import (
	"context"
	"testing"
	"time"

	"github.com/nevindra/bites/job"
	"github.com/nevindra/bites/migrate"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the Components given to Manage, Workers, Every and
// Cron. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

func TestEveryMistakeInAServiceOrATaskIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_task_test.go", []refusal{
		{"a Service with no name is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service whose name has a space is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: "order db", Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service whose name has a quote is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: `a"b`, Stop: svcNoop}) },
			"app: Manage: argument 1 is a Service with no usable name: set Name, the word the log and the errors call it by, with no space, quote or control character", false},
		{"a Service with no function is refused", func(a *bites.App) { here(); a.Manage(bites.Service{Name: "queue"}) },
			`app: Manage: argument 1 is a Service "queue" with no Start, BeforeShutdown or Stop: a service with nothing to run is a mistake; set at least one of them`, false},
		{"a Service registered twice is refused naming both places", func(a *bites.App) {
			a.Manage(atFirst(bites.Service{Name: "queue", Stop: svcNoop}))
			a.Manage(at(bites.Service{Name: "queue", Stop: svcNoop}))
		},
			`app: Manage: "queue" is given twice, first at refusal_task_test.go:%[2]d: a name is one Component; give the second its own name` + "\n\tregistered at refusal_task_test.go:%[1]d", true},
		{"a Component given to Manage after Check is refused", func(a *bites.App) {
			a.Check()
			here()
			a.Manage(bites.Service{Name: "queue", Stop: svcNoop})
		},
			"app: Manage is called after Check, which has compiled every route already: call it before Check, ListenAndServe, Serve or bitetest.New", false},
		{"a nil Component is refused", func(a *bites.App) { here(); a.Manage(nil) },
			"app: Manage: argument 1 is nil: give the value whose life the app manages", false},
		{"a zero Task is refused", func(a *bites.App) { here(); a.Manage(job.Task{}) },
			"app: Manage: argument 1 is the zero Task: make one with job.Every, job.Cron or job.Worker", false},
		{"a nil pointer to a Component is refused", func(a *bites.App) { here(); a.Manage((*bites.Service)(nil)) },
			"app: Manage: argument 1 is a nil *bites.Service: give the value whose life the app manages", false},
		{"a Component with no method of a lifetime is refused naming them", func(a *bites.App) { here(); a.Manage(nameOnly("n")) },
			"app: Manage: argument 1 is a bites_test.nameOnly, which has a ComponentName and none of the methods a lifetime has: add Run(ctx) error, Check(ctx) error, Ready() bool, Migrate(ctx, ...migrate.Set) error, Migrations() migrate.Set or Close() error", false},
		{"a Component with an empty name is refused", func(a *bites.App) { here(); a.Manage(nameOnly("")) },
			"app: Manage: argument 1 is a bites_test.nameOnly whose ComponentName is empty: return the word the log and the errors call it by", false},
		{"a second Migrator is refused naming both", func(a *bites.App) {
			a.Manage(atFirst(migratorA{}))
			a.Manage(at(migratorB{}))
		},
			"app: Manage: b is a second Migrator (the first is a, given at refusal_task_test.go:%[2]d): an app runs its migrations through one; give one\n\tregistered at refusal_task_test.go:%[1]d", true},
		{"migrations with no Migrator are refused", func(a *bites.App) { here(); a.Manage(sourceOnly{}) },
			"app: Manage: src brings migrations, but no Component is a Migrator to run them: give Manage the database pool that runs them", false},
		{"a store on a second database that was not given to Manage is refused naming it", func(a *bites.App) {
			here()
			a.Manage(migratorA{}, targeted{to: migratorB{}})
		},
			"app: Manage: targeted keeps its tables in the database of b, which was not given to app.Manage, so its migrations would not run there and the first request that uses it fails on a missing table: give Manage that database too, as app.Manage(db, pool.Secondary(), store) with pool the one the store was made on", false},
		{"a negative ComponentTimeout is refused", func(*bites.App) { here(); bites.New(bites.Options{ComponentTimeout: -time.Second}) },
			"Options.ComponentTimeout: -1s is not a time to wait: give a positive duration, or zero for 30s", false},
		{"a Worker with no name is refused", func(*bites.App) { here(); job.Worker("", svcNoop) },
			`job.Worker: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as "mail-sender"`, false},
		{"a Worker whose name has a space is refused", func(*bites.App) { here(); job.Worker("mail sender", svcNoop) },
			`job.Worker: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this worker by, such as "mail-sender"`, false},
		{"a Worker with a nil run is refused", func(*bites.App) { here(); job.Worker("mail", nil) },
			`job.Worker("mail"): run is nil: give the function the worker runs until its ctx is cancelled`, false},
		{"an Every with no name is refused", func(*bites.App) { here(); job.Every("", time.Minute, svcNoop) },
			`job.Every: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as "purge-deleted"`, false},
		{"an Every with a nil fn is refused", func(*bites.App) { here(); job.Every("purge", time.Minute, nil) },
			`job.Every("purge"): fn is nil: give the function called once every interval`, false},
		{"an Every with an interval of zero is refused", func(*bites.App) { here(); job.Every("purge", 0, svcNoop) },
			`job.Every("purge"): the interval 0 is not a time between calls: give a positive duration, such as time.Minute`, false},
		{"an Every with a negative interval is refused", func(*bites.App) { here(); job.Every("purge", -time.Second, svcNoop) },
			`job.Every("purge"): the interval -1s is not a time between calls: give a positive duration, such as time.Minute`, false},
		{"an Every given two options values is refused", func(*bites.App) {
			here()
			job.Every("purge", time.Minute, svcNoop, job.EveryOptions{}, job.EveryOptions{AtStart: true})
		},
			`job.Every("purge"): 2 options values were given; give one EveryOptions`, false},
		{"a Cron with no name is refused", func(*bites.App) { here(); job.Cron("", "CRON_TZ=UTC @daily", svcNoop) },
			`job.Cron: the name is empty or has a space, a quote or a control character: give the word the log and the errors call this job by, such as "nightly-report"`, false},
		{"a Cron with a nil fn is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @daily", nil) },
			`job.Cron("report"): fn is nil: give the function called at each time of the schedule`, false},
		{"a Cron whose spec names no time zone is refused showing the spec with one", func(*bites.App) { here(); job.Cron("report", "30 2 * * *", svcNoop) },
			`job.Cron("report"): spec "30 2 * * *" is not a schedule: it names no time zone: start it with one, such as "CRON_TZ=Asia/Jakarta 30 2 * * *" or "CRON_TZ=UTC 30 2 * * *"; a zone is never assumed, because the machine's own is a different schedule on another machine`, false},
		{"a Cron in Local is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=Local @daily", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=Local @daily" is not a schedule: the time zone is Local, the machine's own: two machines of one app would run the job at different times; name the place, such as "CRON_TZ=Asia/Jakarta @daily", or UTC`, false},
		{"a Cron with an empty time zone is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ= @daily", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ= @daily" is not a schedule: the time zone after CRON_TZ= is empty: name a place, such as "CRON_TZ=Asia/Jakarta @daily", or UTC`, false},
		{"a Cron with a time zone that does not load is refused naming zoneinfo", func(*bites.App) { here(); job.Cron("report", "TZ=Mars/Olympus @daily", svcNoop) },
			`job.Cron("report"): spec "TZ=Mars/Olympus @daily" is not a schedule: the time zone "Mars/Olympus" cannot be loaded (unknown time zone Mars/Olympus): check its spelling against the IANA names, such as Asia/Jakarta; if it is spelled right the machine has no zoneinfo, so import _ "time/tzdata" in the main package or build with -tags timetzdata`, false},
		{"a Cron with an empty spec is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC" is not a schedule: the spec is empty: give five fields (minute hour day-of-month month day-of-week) such as "30 2 * * *", or a shortcut such as "@daily"`, false},
		{"a Cron with four fields is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 9 * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 9 * *" is not a schedule: it has 4 fields, want 5 (minute hour day-of-month month day-of-week)`, false},
		{"a Cron with a seconds field is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 9 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 9 * * *" is not a schedule: it has 6 fields, want 5 (minute hour day-of-month month day-of-week): a sixth field for seconds is not supported, the smallest step is a minute; use job.Every for a shorter interval`, false},
		{"a Cron with an hour out of range is refused naming the field", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 25 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 25 * * *" is not a schedule: hour "25": 25 is outside 0-23`, false},
		{"a Cron with a step of zero is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC */0 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC */0 * * * *" is not a schedule: minute "*/0": the step: a step of 0 does nothing: give 1 or more`, false},
		{"a Cron with a step larger than its field is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC */90 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC */90 * * * *" is not a schedule: minute "*/90": the step: 90 is larger than the field 0-59, so it would name only the first value: give 60 or less, or list the values; a longer interval is job.Every`, false},
		{"a Cron with a month name as a step is refused saying a step is a number", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 9 1 */feb *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 9 1 */feb *" is not a schedule: month "*/feb": the step: "feb" is not a number: a step is a count, not a name: write a number from 1 to 12 after the slash, such as */2`, false},
		{"a Cron with a step on a single number is refused with the range to write", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 5/15 * * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 5/15 * * * *" is not a schedule: minute "5/15": a step needs a range or *: write 5-59/15`, false},
		{"a Cron with a range that runs backwards is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 22-2 * * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 22-2 * * *" is not a schedule: hour "22-2": the range 22-2 runs backwards: write it as two ranges, such as 22-23,0-2`, false},
		{"a Cron with a month that is not a name is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 1 july *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 1 july *" is not a schedule: month "july": "july" is not a number or a three-letter name such as "feb"`, false},
		{"a Cron with ? is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 ? * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 ? * *" is not a schedule: day of month "?": ? is not supported: write * for any value`, false},
		{"a Cron with L is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 L * *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 L * *" is not a schedule: day of month "L": "L" is not supported: the last day, the nearest weekday and the nth weekday are not part of the syntax`, false},
		{"a Cron with @every is refused pointing at Every", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @every 5m", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @every 5m" is not a schedule: @every is not a cron spec: an interval is job.Every(name, interval, fn), which has no clock time to line up and so cannot share one run between instances`, false},
		{"a Cron with @reboot is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @reboot", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @reboot" is not a schedule: @reboot is not supported: a job at start is job.EveryOptions{AtStart: true} on job.Every, or a job.Worker`, false},
		{"a Cron with an unknown shortcut is refused listing the shortcuts", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC @fortnightly", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC @fortnightly" is not a schedule: "@fortnightly" is not a shortcut: the shortcuts are @yearly, @annually, @monthly, @weekly, @daily, @midnight and @hourly, each alone`, false},
		{"a Cron that never matches a date is refused", func(*bites.App) { here(); job.Cron("report", "CRON_TZ=UTC 0 0 31 2 *", svcNoop) },
			`job.Cron("report"): spec "CRON_TZ=UTC 0 0 31 2 *" is not a schedule: it never matches a date: day 31 is not in month 2, so no day of any year qualifies; check the day-of-month and month fields`, false},
	})
}

// nameOnly is a Component that has no method of a lifetime.
type nameOnly string

func (n nameOnly) ComponentName() string { return string(n) }

// migratorA and migratorB are two Components that run migrations; sourceOnly brings some.
type (
	migratorA  struct{}
	migratorB  struct{}
	sourceOnly struct{}
	targeted   struct{ to bites.Migrator }
)

func (migratorA) ComponentName() string                         { return "a" }
func (migratorA) Migrate(context.Context, ...migrate.Set) error { return nil }
func (migratorB) ComponentName() string                         { return "b" }
func (migratorB) Migrate(context.Context, ...migrate.Set) error { return nil }
func (sourceOnly) ComponentName() string                        { return "src" }
func (sourceOnly) Migrations() migrate.Set                      { return migrate.Set{} }
func (targeted) ComponentName() string                          { return "targeted" }
func (targeted) Migrations() migrate.Set                        { return migrate.Set{} }
func (t targeted) MigrationTarget() bites.Migrator              { return t.to }
