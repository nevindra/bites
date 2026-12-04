package config_test

import (
	"strings"
	"testing"

	"github.com/nevindra/bites/modules/config"
)

// dotRequired holds every required setting of Config.
const dotRequired = "DB_URL=postgres://u:p@h/d\nDB_POOL_MAX=20\nPEERS=a:1,b:2\n"

func dotFile(content string) config.File {
	return config.File{FS: files(map[string]string{".env": content}), Name: ".env"}
}

func dotSrc(content string, environ ...string) config.Sources {
	return config.Sources{Env: environ, Files: []config.File{dotFile(content)}}
}

func TestADotenvFileFillsSettingsNamedAsTheEnvironmentNamesThem(t *testing.T) {
	c := mustLoad[Config](t, dotSrc(dotRequired+"LISTEN=:9\nTIMEOUT=7s\n"))
	if c.Listen != ":9" || c.Timeout.Seconds() != 7 || c.DB.PoolMax != 20 || c.DB.URL.Reveal() != "postgres://u:p@h/d" {
		t.Fatalf("%+v", c)
	}
}

func TestTheRealEnvironmentBeatsADotenvFileWhichBeatsADefaultAndAFlagBeatsBoth(t *testing.T) {
	s := dotSrc(dotRequired+"LISTEN=:2\nTIMEOUT=2s\n", "LISTEN=:3")
	c := mustLoad[Config](t, s)
	if c.Listen != ":3" || c.Timeout.Seconds() != 2 {
		t.Fatalf("environment > dotenv: %+v", c)
	}
	s.Args = []string{"-listen=:4"}
	if c = mustLoad[Config](t, s); c.Listen != ":4" {
		t.Fatalf("flag > dotenv: %+v", c)
	}
}

func TestALaterFileBeatsAnEarlierOneWhateverItsKind(t *testing.T) {
	fsys := files(map[string]string{".env": dotRequired + "LISTEN=:1\nTIMEOUT=1s\n", ".env.local": "LISTEN=:2\n", "app.yaml": "listen: ':0'\ntimeout: 9s\n"})
	s := config.Sources{Files: []config.File{{FS: fsys, Name: "app.yaml"}, {FS: fsys, Name: ".env"}, {FS: fsys, Name: ".env.local"}}}
	c := mustLoad[Config](t, s)
	if c.Listen != ":2" || c.Timeout.Seconds() != 1 {
		t.Fatalf("%+v", c)
	}
}

func TestTheNameOfADotenvFileIsItsKindWhateverItsDirectory(t *testing.T) {
	for _, name := range []string{".env", ".env.local", "deploy/prod.env", "secrets.env"} {
		fsys := files(map[string]string{name: dotRequired})
		mustLoad[Config](t, config.Sources{Files: []config.File{{FS: fsys, Name: name}}})
	}
}

func TestAMissingDotenvFileIsAnErrorNamingItAndAnOptionalOneIsNot(t *testing.T) {
	s := config.Sources{Env: baseEnv, Files: []config.File{{FS: files(nil), Name: ".env"}}}
	has(t, loadErr[Config](t, s).Error(), ".env: the file does not exist (file .env)")
	s.Files[0].Optional = true
	mustLoad[Config](t, s)
}

func TestADotenvLineOutsideTheSubsetIsRefusedWithItsLineNumberAndNeverWithItsText(t *testing.T) {
	cases := []struct{ name, line, want string }{
		{"no equals", "plain words hunter2", "the line is not NAME=value"},
		{"space before equals", "LISTEN =hunter2", "there is a space before the ="},
		{"bad name", "9APP hunter2=x", "the name before the = is not valid"},
		{"unclosed double", `LISTEN="hunter2`, "LISTEN: the double-quoted value is not closed on this line"},
		{"unclosed single", `LISTEN='hunter2`, "LISTEN: the single-quoted value is not closed on this line"},
		{"text after quote", `LISTEN="a"hunter2`, "LISTEN: there is text after the closing quote"},
		{"unknown escape", `LISTEN="C:\hunter2"`, "LISTEN: a backslash in a double-quoted value is followed by n, r, t"},
		{"escaped dollar", `LISTEN="a\$hunter2"`, `\$ is not an escape`},
		{"expansion braces", `LISTEN=${hunter2}`, "which this file does not expand"},
		{"expansion name", `LISTEN="x$hunter2"`, "which this file does not expand"},
		{"carriage return inside", "LISTEN=a\rhunter2", "the value has a control character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := loadErr[Config](t, dotSrc(dotRequired+tc.line+"\n"))
			text := e.Error()
			has(t, text, tc.want)
			has(t, text, "(file .env, line ")
			if strings.Contains(text, "hunter2") {
				t.Fatalf("the error holds the value:\n%s", text)
			}
		})
	}
}

func TestEveryRefusedDotenvLineIsListedAtOnceWithTheOtherWrongSettings(t *testing.T) {
	content := "DB_URL=x\nbroken one\nDB_POOL_MAX=0\n  PEERS=a\nalso broken\n"
	e := loadErr[Config](t, dotSrc(content))
	text := e.Error()
	has(t, text, "(file .env, line 2)")
	has(t, text, "(file .env, line 5)")
	lines := 0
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
	e := loadErr[Config](t, dotSrc(dotRequired+"LISTEN=:1\nLISTEN=:2\n"))
	has(t, e.Error(), "LISTEN is already set on line 4; set a name once in a file (file .env, line 5)")
}

func TestTheDotenvSubsetReadsExportCommentsQuotesAndEscapesAsDocumented(t *testing.T) {
	type S struct {
		Plain, Spaced, Quoted, Literal, Hash, Empty, Blank, Dollars, Last string
	}
	type T struct {
		Plain   string `env:"PLAIN"`
		Spaced  string `env:"SPACED"`
		Quoted  string `env:"QUOTED"`
		Literal string `env:"LITERAL"`
		Hash    string `env:"HASH"`
		Empty   string `env:"EMPTY"`
		Blank   string `env:"BLANK"`
		Dollars string `env:"DOLLARS"`
		Last    string `env:"LAST"`
	}
	content := "\xef\xbb\xbf# a comment\r\n" +
		"\n" +
		"export PLAIN=plain value   # trailing comment\r\n" +
		"SPACED=  spaced  \n" +
		"QUOTED=\"two\\nlines\\t\\\"q\\\" \\\\ # not a comment\" # a comment\n" +
		"LITERAL='literal \\n ${NOT} $EXPANDED'\n" +
		"HASH=has#hash and 'quotes' and \"more\"\n" +
		"EMPTY=\n" +
		"BLANK=\"\"\n" +
		"DOLLARS=a$ b $1 $\n" +
		"OTHER=ignored\n" +
		"LAST=last"
	got := mustLoad[T](t, dotSrc(content))
	want := T{Plain: "plain value", Spaced: "spaced", Quoted: "two\nlines\t\"q\" \\ # not a comment", Literal: `literal \n ${NOT} $EXPANDED`,
		Hash: `has#hash and 'quotes' and "more"`, Empty: "", Blank: "", Dollars: "a$ b $1 $", Last: "last"}
	if got != want {
		t.Fatalf("got  %#v\nwant %#v", got, want)
	}
}

func TestADotenvVariableNoFieldNamesIsNotReadButANearMissOfOneIs(t *testing.T) {
	e := loadErr[Config](t, dotSrc(dotRequired+"LISTN=:1\nPOSTGRES_PASSWORD=hunter2\nHOME=/root\nOTHER=1\n"))
	text := e.Error()
	has(t, text, "LISTN: unknown setting (file .env, line 4); did you mean LISTEN?")
	for _, name := range []string{"POSTGRES_PASSWORD", "HOME", "OTHER"} {
		if strings.Contains(text, name) {
			t.Fatalf("%s is not a setting and is not read:\n%s", name, text)
		}
	}
}

func TestAValueInTheDotenvFileThatIsWrongForItsTypeIsAnErrorWithoutTheValue(t *testing.T) {
	e := loadErr[Config](t, dotSrc("DB_URL=x\nDB_POOL_MAX=hunter2\nPEERS=a\n"))
	has(t, e.Error(), "DB_POOL_MAX: expected an integer (file .env, line 2)")
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatalf("the error holds the value:\n%s", e.Error())
	}
}

func TestARequiredSettingMissingEverywhereNamesTheDotenvFileAmongTheWaysToSetIt(t *testing.T) {
	e := loadErr[Config](t, dotSrc("DB_URL=x\n"))
	has(t, e.Error(), "DB_POOL_MAX: missing; set -db-pool-max, DB_POOL_MAX or DB_POOL_MAX in .env")
}

func TestADotenvFileOverTheSizeCapIsRefused(t *testing.T) {
	big := strings.Repeat("# filler\n", 1<<17)
	e := loadErr[Config](t, dotSrc(big))
	has(t, e.Error(), ".env: the file is over 1048576 bytes")
}

func TestAMapIsReadFromAFileOnlyAndADotenvVariableForItIsRefusedSaying(t *testing.T) {
	e := loadErr[Complex](t, dotSrc("LABELS=a\n"))
	has(t, e.Error(), `LABELS: a map or a list of structs is read from a file only; set "labels" in a JSON or YAML file (file .env, line 1)`)
}

func TestTheUsageNamesTheOrderOfOrigins(t *testing.T) {
	s := dotSrc(dotRequired)
	s.Args = []string{"-h"}
	_, err := config.Load[Config](s)
	has(t, err.Error(), "a flag beats the environment, which beats a file, which beats the default")
}
