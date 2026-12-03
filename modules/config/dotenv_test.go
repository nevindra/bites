package config_test

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/nevindra/bites/modules/config"
)

// dotCfg is a Config whose every required setting a dotenv file can hold.
const dotRequired = "APP_DB_URL=postgres://u:p@h/d\nAPP_DB_POOL_MAX=20\nAPP_DB_READ_ONLY=false\nAPP_PEERS=a:1,b:2\n"

func dot(content string) fstest.MapFS { return files(map[string]string{".env": content}) }

func TestADotenvFileFillsSettingsNamedAsTheEnvironmentNamesThem(t *testing.T) {
	c := mustLoad[Config](t, config.Env("APP", nil), config.EnvFile(dot(dotRequired+"APP_LISTEN=:9\nAPP_TIMEOUT=7s\n"), ".env"))
	if c.Listen != ":9" || c.Timeout.Seconds() != 7 || c.DB.PoolMax != 20 || c.DB.URL.Reveal() != "postgres://u:p@h/d" {
		t.Fatalf("%+v", c)
	}
}

func TestTheRealEnvironmentBeatsADotenvFileWhichBeatsAFileWhichBeatsADefault(t *testing.T) {
	file := files(map[string]string{"app.yaml": "listen: ':1'\ntimeout: 1s\ndb:\n  pool_max: 3\n"})
	d := dot("APP_LISTEN=:2\nAPP_TIMEOUT=2s\nAPP_DB_POOL_MAX=30\n" + "APP_DB_URL=x\nAPP_DB_READ_ONLY=0\nAPP_PEERS=a\n")
	opts := func(environ ...string) []config.Option {
		return []config.Option{config.File(file, "app.yaml"), config.Env("APP", environ), config.EnvFile(d, ".env")}
	}
	c := mustLoad[Config](t, opts("APP_LISTEN=:3")...)
	if c.Listen != ":3" || c.Timeout.Seconds() != 2 || c.DB.PoolMax != 30 {
		t.Fatalf("environment > dotenv > file: %+v", c)
	}
	c = mustLoad[Config](t, append(opts(), config.Flags([]string{"-listen=:4"}))...)
	if c.Listen != ":4" {
		t.Fatalf("flag > dotenv: %+v", c)
	}
	c = mustLoad[Config](t, config.Env("APP", []string{"APP_DB_URL=x", "APP_DB_READ_ONLY=0", "APP_PEERS=a"}), config.File(file, "app.yaml"))
	if c.Listen != ":1" {
		t.Fatalf("without a dotenv file the file answers: %+v", c)
	}
}

func TestTheOrderOfOptionsDoesNotMoveADotenvFileAcrossTheEnvironment(t *testing.T) {
	d := dot(dotRequired + "APP_LISTEN=:2\n")
	a := mustLoad[Config](t, config.EnvFile(d, ".env"), config.Env("APP", []string{"APP_LISTEN=:3"}))
	b := mustLoad[Config](t, config.Env("APP", []string{"APP_LISTEN=:3"}), config.EnvFile(d, ".env"))
	if a.Listen != ":3" || b.Listen != ":3" {
		t.Fatalf("a = %q, b = %q", a.Listen, b.Listen)
	}
}

func TestALaterDotenvFileBeatsAnEarlierOne(t *testing.T) {
	fsys := files(map[string]string{".env": dotRequired + "APP_LISTEN=:1\nAPP_TIMEOUT=1s\n", ".env.local": "APP_LISTEN=:2\n"})
	c := mustLoad[Config](t, config.Env("APP", nil), config.EnvFile(fsys, ".env"), config.EnvFile(fsys, ".env.local"))
	if c.Listen != ":2" || c.Timeout.Seconds() != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestAMissingDotenvFileIsAnErrorNamingItAndAnOptionalOneIsNot(t *testing.T) {
	e := loadErr[Config](t, config.Env("APP", []string{"APP_DB_URL=x"}), config.EnvFile(files(nil), ".env"))
	has(t, e.Error(), ".env: the file does not exist (env file .env)")
	mustLoad[Config](t, env(), config.OptionalEnvFile(files(nil), ".env"))
	if _, err := config.Load[Config](env(), config.OptionalEnvFile(dot("not a line\n"), ".env")); err == nil {
		t.Fatal("an optional dotenv file that exists and is wrong must still be an error")
	}
}

func TestEnvFileWithoutEnvIsAPanicNamingTheCallAndTheWayOut(t *testing.T) {
	panicNamingThisFile(t, `config.Env("APP", nil) to read only the file`, func() {
		_, _ = config.Load[Config](config.EnvFile(dot(dotRequired), ".env"))
	})
}

func TestEnvFileRefusesANilFSAndANameThatIsNotAPathInsideIt(t *testing.T) {
	panicNamingThisFile(t, "the fs.FS is nil", func() { config.EnvFile(nil, ".env") })
	panicNamingThisFile(t, "not a path inside the fs.FS", func() { config.OptionalEnvFile(dot(""), "/etc/app/.env") })
	panicNamingThisFile(t, "not a path inside the fs.FS", func() { config.EnvFile(dot(""), "../.env") })
}

func TestADotenvLineOutsideTheSubsetIsRefusedWithItsLineNumberAndNeverWithItsText(t *testing.T) {
	cases := []struct{ name, line, want string }{
		{"no equals", "plain words hunter2", "the line is not NAME=value"},
		{"space before equals", "APP_LISTEN =hunter2", "there is a space before the ="},
		{"bad name", "9APP hunter2=x", "the name before the = is not valid"},
		{"unclosed double", `APP_LISTEN="hunter2`, "APP_LISTEN: the double-quoted value is not closed on this line"},
		{"unclosed single", `APP_LISTEN='hunter2`, "APP_LISTEN: the single-quoted value is not closed on this line"},
		{"text after quote", `APP_LISTEN="a"hunter2`, "APP_LISTEN: there is text after the closing quote"},
		{"unknown escape", `APP_LISTEN="C:\hunter2"`, "APP_LISTEN: a backslash in a double-quoted value is followed by n, r, t"},
		{"escaped dollar", `APP_LISTEN="a\$hunter2"`, `\$ is not an escape`},
		{"expansion braces", `APP_LISTEN=${hunter2}`, "which this file does not expand"},
		{"expansion name", `APP_LISTEN="x$hunter2"`, "which this file does not expand"},
		{"carriage return inside", "APP_LISTEN=a\rhunter2", "the value has a control character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot(dotRequired+tc.line+"\n"), ".env"))
			text := e.Error()
			has(t, text, tc.want)
			has(t, text, "(env file .env, line ")
			if strings.Contains(text, "hunter2") {
				t.Fatalf("the error holds the value:\n%s", text)
			}
		})
	}
}

func TestEveryRefusedDotenvLineIsListedAtOnceWithTheOtherWrongSettings(t *testing.T) {
	content := "APP_DB_URL=x\nbroken one\nAPP_DB_POOL_MAX=0\n  APP_DB_READ_ONLY=false\nalso broken\nAPP_PEERS=a\n"
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot(content), ".env"))
	text := e.Error()
	has(t, text, "(env file .env, line 2)")
	has(t, text, "(env file .env, line 5)")
	var lines int
	for _, p := range e.Problems {
		if p.Key == ".env" {
			lines++
		}
	}
	if lines != 2 {
		t.Fatalf("%d dotenv problems, want 2:\n%s", lines, text)
	}
}

func TestADotenvNameSetTwiceIsRefusedNamingBothLines(t *testing.T) {
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot(dotRequired+"APP_LISTEN=:1\nAPP_LISTEN=:2\n"), ".env"))
	has(t, e.Error(), "APP_LISTEN is already set on line 5; set a name once in a file (env file .env, line 6)")
}

func TestTheDotenvSubsetReadsExportCommentsQuotesAndEscapesAsDocumented(t *testing.T) {
	type S struct {
		Plain, Spaced, Quoted, Literal, Hash, Empty, Blank, Dollars, Last string
	}
	content := "\xef\xbb\xbf# a comment\r\n" +
		"\n" +
		"export APP_PLAIN=plain value   # trailing comment\r\n" +
		"APP_SPACED=  spaced  \n" +
		"APP_QUOTED=\"two\\nlines\\t\\\"q\\\" \\\\ # not a comment\" # a comment\n" +
		"APP_LITERAL='literal \\n ${NOT} $EXPANDED'\n" +
		"APP_HASH=has#hash and 'quotes' and \"more\"\n" +
		"APP_EMPTY=\n" +
		"APP_BLANK=\"\"\n" +
		"APP_DOLLARS=a$ b $1 $\n" +
		"OTHER=ignored\n" +
		"APP_LAST=last"
	got := mustLoad[S](t, config.Env("APP", nil), config.EnvFile(dot(content), ".env"))
	want := S{Plain: "plain value", Spaced: "spaced", Quoted: "two\nlines\t\"q\" \\ # not a comment", Literal: `literal \n ${NOT} $EXPANDED`,
		Hash: `has#hash and 'quotes' and "more"`, Empty: "", Blank: "", Dollars: "a$ b $1 $", Last: "last"}
	if got != want {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

func TestADotenvVariableUnderThePrefixThatNoSettingMapsToIsRefusedAndNamesTheLine(t *testing.T) {
	e := loadErr[Config](t, config.Env("APP", nil, "APP_CONFIG"), config.EnvFile(dot(dotRequired+"APP_LISTN=:1\nAPP_CONFIG=/x\nAPP_PORT=1\n"), ".env"))
	text := e.Error()
	has(t, text, "APP_LISTN: unknown setting (env file .env, line 5); did you mean APP_LISTEN?")
	if strings.Contains(text, "APP_CONFIG") {
		t.Fatalf("a name listed as not a setting is skipped in a dotenv file too:\n%s", text)
	}
	if strings.Contains(text, "Kubernetes") {
		t.Fatalf("the Kubernetes hint is for the real environment:\n%s", text)
	}
}

func TestADotenvVariableOutsideThePrefixIsNotReadAndTheLoggerSaysWhichWereLeftOut(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	mustLoad[Config](t, config.Env("APP", nil), config.EnvFile(dot(dotRequired+"POSTGRES_PASSWORD=hunter2\nOTHER=1\n"), ".env"), config.Logger(log))
	out := buf.String()
	has(t, out, `msg="config: env file variables outside the prefix were not read"`)
	has(t, out, "file=.env")
	has(t, out, "names=POSTGRES_PASSWORD,OTHER")
	if strings.Contains(out, "hunter2") {
		t.Fatalf("a value reached the log:\n%s", out)
	}
}

func TestTheLoggerNamesTheLineOfTheDotenvFileThatWon(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	mustLoad[Config](t, config.Env("APP", []string{"APP_LISTEN=:3"}), config.EnvFile(dot(dotRequired+"APP_LISTEN=:2\nAPP_TIMEOUT=2s\n"), ".env"), config.Logger(log))
	out := buf.String()
	has(t, out, `key=timeout value=2s origin="env file .env, line 6"`)
	has(t, out, `key=listen value=:3 origin="env APP_LISTEN"`)
	has(t, out, `key=db.url value=[redacted] origin="env file .env, line 1"`)
}

func TestAValueInTheDotenvFileThatIsWrongForItsTypeIsAnErrorWithoutTheValue(t *testing.T) {
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot("APP_DB_URL=x\nAPP_DB_POOL_MAX=hunter2\nAPP_DB_READ_ONLY=0\nAPP_PEERS=a\n"), ".env"))
	has(t, e.Error(), "db.pool_max: expected an integer (env file .env, line 2)")
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatalf("the error holds the value:\n%s", e.Error())
	}
}

func TestASecretIsReadFromAFileNamedInADotenvFileWithTheSameRulesAsTheEnvironment(t *testing.T) {
	sec := files(map[string]string{"run/secrets/db_url": "postgres://x\n"})
	d := dot("APP_DB_URL_FILE=/run/secrets/db_url\nAPP_DB_POOL_MAX=1\nAPP_DB_READ_ONLY=0\nAPP_PEERS=a\n")
	c := mustLoad[Config](t, config.Env("APP", nil), config.EnvFile(d, ".env"), config.SecretFiles(sec))
	if c.DB.URL.Reveal() != "postgres://x" {
		t.Fatalf("%q", c.DB.URL.Reveal())
	}
	c = mustLoad[Config](t, config.Env("APP", []string{"APP_DB_URL=y"}), config.EnvFile(d, ".env"), config.SecretFiles(sec))
	if c.DB.URL.Reveal() != "y" {
		t.Fatal("the real environment names the secret by its variable, and the dotenv _FILE variable is not read beside it")
	}
}

func TestASecretSetByBothTheVariableAndItsFileVariableInOneDotenvFileIsRefused(t *testing.T) {
	d := dot("APP_DB_URL=x\nAPP_DB_URL_FILE=/y\n")
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(d, ".env"), config.SecretFiles(files(nil)))
	has(t, e.Error(), "db.url: APP_DB_URL and APP_DB_URL_FILE are both set; set one (env file .env, line 2)")
}

func TestARequiredSettingMissingEverywhereNamesTheDotenvFileAmongTheWaysToSetIt(t *testing.T) {
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot("APP_DB_URL=x\n"), ".env"))
	has(t, e.Error(), "db.pool_max: missing; set APP_DB_POOL_MAX or APP_DB_POOL_MAX in .env")
}

func TestADotenvFileOverTheSizeCapIsRefused(t *testing.T) {
	big := strings.Repeat("# filler\n", 1<<17)
	e := loadErr[Config](t, config.Env("APP", nil), config.EnvFile(dot(big), ".env"))
	has(t, e.Error(), ".env: the file is over 1048576 bytes")
}

func TestAMapIsReadFromAFileOnlyAndADotenvVariableForItIsRefusedSaying(t *testing.T) {
	type M struct {
		Labels map[string]string
	}
	e := loadErr[M](t, config.Env("APP", nil), config.EnvFile(dot("APP_LABELS=a\n"), ".env"))
	has(t, e.Error(), "APP_LABELS: unknown setting (env file .env, line 1); a map or a list of structs is read from a file only, set labels in the file")
}

// panicNamingThisFile is mustPanic for a test file of its own.
func panicNamingThisFile(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want one containing %q", want)
		}
		s := fmt.Sprint(r)
		if !strings.Contains(s, want) || !strings.Contains(s, "called at ") || !strings.Contains(s, "dotenv_test.go:") {
			t.Fatalf("panic = %q\nwant it to contain %q and name this file", s, want)
		}
	}()
	f()
}

func TestUsageNamesTheDotenvFileInTheOrderOfOrigins(t *testing.T) {
	_, err := config.Load[Config](env(), config.EnvFile(dot(dotRequired), ".env"), config.Flags([]string{"-h"}))
	has(t, err.Error(), "a flag beats the environment, which beats a dotenv file, which beats a file, which beats the default")
}
