package config_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nevindra/bites"
	"github.com/nevindra/bites/modules/config"
)

type DB struct {
	URL      config.Secret `env:"DB_URL"`
	PoolMax  int           `env:"DB_POOL_MAX" flag:"db-pool-max" validate:"min=1,max=100" example:"20"`
	ReadOnly bool          `env:"DB_READ_ONLY" default:"false"`
}

type Config struct {
	Listen  string            `env:"LISTEN" flag:"listen" default:":8080"`
	Timeout time.Duration     `env:"TIMEOUT" default:"5s"`
	DB      DB                // an untagged struct groups its fields
	Peers   []string          `env:"PEERS"`
	Trace   bites.Opt[string] `env:"TRACE"`
}

// baseEnv sets every required setting of Config.
var baseEnv = []string{"DB_URL=postgres://u:p@h/d", "DB_POOL_MAX=20", "PEERS=a:1,b:2"}

func src(extra ...string) config.Sources {
	return config.Sources{Env: append(append([]string{}, baseEnv...), extra...)}
}

func files(m map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for k, v := range m {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return fsys
}

func mustLoad[T any](t *testing.T, s config.Sources) T {
	t.Helper()
	v, err := config.Load[T](s)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return v
}

func loadErr[T any](t *testing.T, s config.Sources) *config.Error {
	t.Helper()
	_, err := config.Load[T](s)
	var ce *config.Error
	if !errors.As(err, &ce) {
		t.Fatalf("Load error = %v, want a *config.Error", err)
	}
	return ce
}

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic, want one containing %q", want)
		}
		s := fmt.Sprint(r)
		if !strings.Contains(s, want) {
			t.Fatalf("panic = %q\nwant it to contain %q", s, want)
		}
		if !strings.Contains(s, "called at ") || !strings.Contains(s, "config_test.go:") {
			t.Fatalf("panic = %q does not name where Load was called", s)
		}
	}()
	f()
}

func has(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Fatalf("got:\n%s\nwant it to contain %q", got, want)
	}
}

func TestAFlagBeatsTheEnvironmentWhichBeatsAFileWhichBeatsADefault(t *testing.T) {
	file := files(map[string]string{"app.yaml": "listen: ':1'\ntimeout: 1s\n"})
	s := src("LISTEN=:2", "TIMEOUT=2s")
	s.Files = []config.File{{FS: file, Name: "app.yaml"}}
	s.Args = []string{"-listen", ":3"}
	c := mustLoad[Config](t, s)
	if c.Listen != ":3" || c.Timeout != 2*time.Second {
		t.Fatalf("flag > env > file: %+v", c)
	}
	s.Args = nil
	if c = mustLoad[Config](t, s); c.Listen != ":2" {
		t.Fatalf("env > file: %+v", c)
	}
	s.Env = baseEnv
	if c = mustLoad[Config](t, s); c.Listen != ":1" || c.Timeout != time.Second {
		t.Fatalf("file > default: %+v", c)
	}
	s.Files = nil
	if c = mustLoad[Config](t, s); c.Listen != ":8080" || c.Timeout != 5*time.Second {
		t.Fatalf("default: %+v", c)
	}
}

func TestALaterFileBeatsAnEarlierOne(t *testing.T) {
	fsys := files(map[string]string{"base.yaml": "listen: ':1'\ntimeout: 1s\n", "local.json": `{"listen": ":2"}`})
	s := src()
	s.Files = []config.File{{FS: fsys, Name: "base.yaml"}, {FS: fsys, Name: "local.json"}}
	c := mustLoad[Config](t, s)
	if c.Listen != ":2" || c.Timeout != time.Second {
		t.Fatalf("%+v", c)
	}
}

func TestAMissingFileIsAnErrorNamingItAndAnOptionalFileIsNot(t *testing.T) {
	s := src()
	s.Files = []config.File{{FS: files(nil), Name: "app.yaml"}}
	e := loadErr[Config](t, s)
	has(t, e.Error(), "app.yaml: the file does not exist (file app.yaml)")
	s.Files[0].Optional = true
	mustLoad[Config](t, s)
	// an optional file that exists and is wrong is still an error
	s.Files = []config.File{{FS: files(map[string]string{"app.json": "{"}), Name: "app.json", Optional: true}}
	has(t, loadErr[Config](t, s).Error(), "app.json: not valid JSON")
}

func TestTheNamesOfASettingAreItsTagsAndNeverDerivedFromTheField(t *testing.T) {
	type S struct {
		DatabaseURL string `env:"DATABASE_URL" flag:"database-url"`
		Port        int    `flag:"port"`
		Region      string `env:"AWS_REGION"`
	}
	c := mustLoad[S](t, config.Sources{Env: []string{"DATABASE_URL=a", "APP_DATABASE_URL=b", "AWS_REGION=eu", "REGION=x"}, Args: []string{"--port=80"}})
	if c.DatabaseURL != "a" || c.Port != 80 || c.Region != "eu" {
		t.Fatalf("%+v", c)
	}
	e := loadErr[S](t, config.Sources{})
	has(t, e.Error(), "DATABASE_URL: missing; set -database-url or DATABASE_URL")
	has(t, e.Error(), "-port: missing; set -port")
	has(t, e.Error(), "AWS_REGION: missing; set AWS_REGION")
}

type noTags struct{ PoolMax int }
type badEnv struct {
	A int `env:"9A"`
}
type badEnvOptions struct {
	A int `env:"A,required"`
}
type badFlag struct {
	A int `flag:"-a"`
}
type helpFlag struct {
	A int `flag:"help"`
}
type twoEnv struct {
	A int `env:"X"`
	B int `env:"X"`
}
type twoFlag struct {
	A int `env:"A" flag:"x"`
	B int `env:"B" flag:"x"`
}
type twoKey struct {
	A int `env:"X_Y"`
	B int `flag:"x-y"`
}
type taggedGroup struct {
	G struct {
		A int `env:"A"`
	} `env:"G"`
}
type secretFlag struct {
	Key config.Secret `env:"KEY" flag:"key"`
}

func TestAFieldWithNoEnvOrFlagTagAndAMistakeInATagArePanicsNamingTheFieldAndTheLine(t *testing.T) {
	mustPanic(t, `config.Load[noTags]: field PoolMax has no env or flag tag, so no origin can fill it; write env:"POOL_MAX"`, func() { config.Load[noTags](config.Sources{}) })
	mustPanic(t, `field A has the tag env:"9A", which is not a variable name`, func() { config.Load[badEnv](config.Sources{}) })
	mustPanic(t, `field A has the tag env:"A,required", which is not a variable name`, func() { config.Load[badEnvOptions](config.Sources{}) })
	mustPanic(t, `field A has the tag flag:"-a", which is not a flag name (lower-case words joined by -): write the name without its dash`, func() { config.Load[badFlag](config.Sources{}) })
	mustPanic(t, `flag:"help", which -h and -help own`, func() { config.Load[helpFlag](config.Sources{}) })
	mustPanic(t, `twoEnv]: A and B are both read from the variable X; give one another env tag`, func() { config.Load[twoEnv](config.Sources{}) })
	mustPanic(t, `twoFlag]: A and B are both read from the flag -x; give one another flag tag`, func() { config.Load[twoFlag](config.Sources{}) })
	mustPanic(t, `A and B are both the key "x_y" of a JSON or YAML file`, func() { config.Load[twoKey](config.Sources{}) })
	mustPanic(t, `field G is a struct, a group of settings, so it takes no tag`, func() { config.Load[taggedGroup](config.Sources{}) })
	mustPanic(t, `field Key is a bites.Secret, which has no flag`, func() { config.Load[secretFlag](config.Sources{}) })
}

func TestADurationAnIntegerAndABoolDecodeFromTextAsAQueryParameterDoes(t *testing.T) {
	type S struct {
		D time.Duration `env:"D"`
		N int8          `env:"N"`
		U uint16        `env:"U"`
		F float32       `env:"F"`
		B bool          `env:"B"`
		T time.Time     `env:"T"`
		Y bites.Date    `env:"Y"`
	}
	c := mustLoad[S](t, config.Sources{Env: []string{"D=1m30s", "N=-7", "U=65535", "F=0.5", "B=1", "T=2026-01-02T03:04:05Z", "Y=2026-02-03"}})
	if c.D != 90*time.Second || c.N != -7 || c.U != 65535 || c.F != 0.5 || !c.B || c.T.Year() != 2026 || c.Y.String() != "2026-02-03" {
		t.Fatalf("%+v", c)
	}
	e := loadErr[S](t, config.Sources{Env: []string{"D=30", "N=300", "U=-1", "F=abc", "B=yes", "T=today", "Y=3 Feb"}})
	for _, want := range []string{
		"D: expected a duration such as 5s or 1m30s (env D)",
		"N: expected an integer between -128 and 127 (env N)",
		"U: expected a non-negative integer (env U)",
		"F: expected a number (env F)",
		"B: expected true or false (env B)",
		"T: expected an RFC 3339 time with an offset (env T)",
		"Y: expected a date as YYYY-MM-DD (env Y)",
	} {
		has(t, e.Error(), want)
	}
}

func TestAYAMLScalarIsTheTextWrittenSoNoIsNotFalse(t *testing.T) {
	type S struct {
		Mode string `env:"MODE"`
		On   bool   `env:"ON"`
	}
	s := config.Sources{Files: []config.File{{FS: files(map[string]string{"a.yaml": "mode: no\non: no\n"}), Name: "a.yaml"}}}
	e := loadErr[S](t, s)
	has(t, e.Error(), "ON: expected true or false (file a.yaml, line 2)")
	if len(e.Problems) != 1 {
		t.Fatal(e)
	}
}

func TestAJSONNumberIsTheDigitsWritten(t *testing.T) {
	type S struct {
		N int     `env:"N"`
		F float64 `env:"F"`
	}
	s := config.Sources{Files: []config.File{{FS: files(map[string]string{"a.json": `{"n": 1e3, "f": 2.50}`}), Name: "a.json"}}}
	e := loadErr[S](t, s)
	has(t, e.Error(), "N: expected an integer (file a.json, line 1)")
	if len(e.Problems) != 1 {
		t.Fatal(e)
	}
}

func TestADuplicateKeyNullAndYAMLAnchorInAFileAreRefusedWithTheLine(t *testing.T) {
	type S struct {
		A string `env:"A"`
		B string `env:"B"`
	}
	read := func(name, text string) string {
		return loadErr[S](t, config.Sources{Files: []config.File{{FS: files(map[string]string{name: text}), Name: name}}}).Error()
	}
	has(t, read("a.yaml", "a: 1\nb: 2\na: 3\n"), "a: duplicate key; first written at line 1 (file a.yaml, line 3)")
	has(t, read("a.json", "{\"a\": 1,\n\"b\": null}"), "b: null is not a value, remove the key (file a.json, line 2)")
	has(t, read("a.yaml", "a: &x 1\nb: *x\n"), "a tag, an anchor or a merge key is a second way to write a value")
}

func TestAPlainFieldIsRequiredAndTheErrorNamesEveryWayToSetIt(t *testing.T) {
	s := config.Sources{Files: []config.File{{FS: files(map[string]string{"a.yaml": "{}"}), Name: "a.yaml"}, {FS: files(map[string]string{".env": ""}), Name: ".env"}}}
	e := loadErr[Config](t, s)
	has(t, e.Error(), `DB_URL: missing; set DB_URL, "db_url" in a.yaml or DB_URL in .env`)
	has(t, e.Error(), `PEERS: missing; set PEERS, "peers" in a.yaml or PEERS in .env`)
}

func TestAnOptFieldMayBeAbsentAndSaysSoThroughGetAndOr(t *testing.T) {
	c := mustLoad[Config](t, src())
	if _, ok := c.Trace.Get(); ok || c.Trace.Or("off") != "off" {
		t.Fatalf("%+v", c.Trace)
	}
	c = mustLoad[Config](t, src("TRACE=on"))
	if v, ok := c.Trace.Get(); !ok || v != "on" {
		t.Fatalf("%+v", c.Trace)
	}
	c = mustLoad[Config](t, src("TRACE="))
	if v, ok := c.Trace.Get(); !ok || v != "" {
		t.Fatalf("an empty value is present: %+v", c.Trace)
	}
}

type listDefaults struct {
	Origins []string `env:"ORIGINS" default:"http://localhost:3000, http://a"`
	Ports   []int    `env:"PORTS" default:""`
}

func TestAListDefaultIsTheCommaSeparatedTextTheEnvironmentTakesAndTheEnvironmentReplacesIt(t *testing.T) {
	c := mustLoad[listDefaults](t, config.Sources{})
	if !reflect.DeepEqual(c.Origins, []string{"http://localhost:3000", "http://a"}) || len(c.Ports) != 0 {
		t.Fatalf("%+v", c)
	}
	c = mustLoad[listDefaults](t, config.Sources{Env: []string{"ORIGINS=x", "PORTS=1, 2"}})
	if !reflect.DeepEqual(c.Origins, []string{"x"}) || !reflect.DeepEqual(c.Ports, []int{1, 2}) {
		t.Fatalf("%+v", c)
	}
}

type badDefaultType struct {
	T time.Duration `env:"T" default:"5 seconds"`
}
type badDefaultRule struct {
	N int `env:"N" default:"500" validate:"min=1,max=100"`
}
type badListDefault struct {
	P []int `env:"P" default:"80,http"`
}
type optDefault struct {
	A bites.Opt[string] `env:"A" default:"x"`
}
type mapDefault struct {
	M map[string]string `env:"M" default:"a=b"`
}

func TestADefaultItsTypeOrItsRulesRefuseIsAPanicNamingTheFieldAndTheText(t *testing.T) {
	mustPanic(t, `the default of T, "5 seconds", is refused: expected a duration such as 5s or 1m30s`, func() { config.Load[badDefaultType](config.Sources{}) })
	mustPanic(t, `the default of N, "500", is refused: expected an integer between 1 and 100`, func() { config.Load[badDefaultRule](config.Sources{}) })
	mustPanic(t, `the default of P, "80,http", is refused: [1] expected an integer`, func() { config.Load[badListDefault](config.Sources{}) })
	mustPanic(t, `field A: default:"x": a default removes the absence an Opt exists to report`, func() { config.Load[optDefault](config.Sources{}) })
	mustPanic(t, `field M has a default tag, but a map or a list of structs is read from a file only`, func() { config.Load[mapDefault](config.Sources{}) })
}

func TestAValueSentBadlyIsAnErrorAndNeverFallsBackToTheDefault(t *testing.T) {
	e := loadErr[Config](t, src("TIMEOUT=soon"))
	has(t, e.Error(), "TIMEOUT: expected a duration such as 5s or 1m30s (env TIMEOUT)")
}

type rules struct {
	Name    string   `env:"NAME" validate:"min=3,max=8"`
	Mode    string   `env:"MODE" validate:"oneof=fast slow"`
	Slug    string   `env:"SLUG" pattern:"^[a-z0-9-]+$"`
	Mail    string   `env:"MAIL" validate:"email"`
	Pool    int      `env:"POOL" validate:"min=1,max=100"`
	Step    int      `env:"STEP" validate:"multipleof=5"`
	Ratio   float64  `env:"RATIO" validate:"min=0.5,max=2"`
	Level   int      `env:"LEVEL" validate:"oneof=1 2 3"`
	Hosts   []string `env:"HOSTS" validate:"min=1,max=3,unique,dive,min=2"`
	Origins []string `env:"ORIGINS" validate:"dive,url"`
}

var goodRules = []string{"NAME=abcd", "MODE=fast", "SLUG=a-b", "MAIL=a@b.co", "POOL=5", "STEP=10", "RATIO=1", "LEVEL=2", "HOSTS=aa,bb", "ORIGINS=http://a.test"}

func TestAValidateTagIsCheckedWithTheSentencesOfAnInputAndNeverHoldsTheValue(t *testing.T) {
	mustLoad[rules](t, config.Sources{Env: goodRules})
	e := loadErr[rules](t, config.Sources{Env: []string{"NAME=hunter22hunter", "MODE=medium", "SLUG=Hunter2!", "MAIL=hunter2", "POOL=500", "STEP=12", "RATIO=3", "LEVEL=7", "HOSTS=a,a,b,c", "ORIGINS=hunter2"}})
	text := e.Error()
	for _, want := range []string{
		"NAME: must be between 3 and 8 characters (env NAME)",
		"MODE: expected one of: fast, slow (env MODE)",
		"SLUG: must match the pattern",
		"MAIL: must be an email address (env MAIL)",
		"POOL: expected an integer between 1 and 100 (env POOL)",
		"STEP: ",
		"RATIO: expected a number between 0.5 and 2 (env RATIO)",
		"LEVEL: expected one of: 1, 2, 3 (env LEVEL)",
		"HOSTS: must have between 1 and 3 items (env HOSTS)",
		"ORIGINS[0]: ",
	} {
		has(t, text, want)
	}
	if strings.Contains(text, "hunter") {
		t.Fatalf("the error holds a value:\n%s", text)
	}
	e = loadErr[rules](t, config.Sources{Env: append([]string{"HOSTS=aa,aa"}, goodRules[:8]...)})
	has(t, e.Error(), "HOSTS[1]: repeats an earlier item (env HOSTS)")
	e = loadErr[rules](t, config.Sources{Env: append([]string{"HOSTS=a,bb"}, goodRules[:8]...)})
	has(t, e.Error(), "HOSTS[0]: must be at least 2 characters (env HOSTS)")
}

func TestAValidateTagIsCheckedOnAValueReadFromAFileAndOnAFlag(t *testing.T) {
	file := config.File{FS: files(map[string]string{"a.yaml": "pool: 0\nhosts: [a]\n"}), Name: "a.yaml"}
	e := loadErr[rules](t, config.Sources{Env: goodRules[:4], Files: []config.File{file}})
	has(t, e.Error(), "POOL: expected an integer between 1 and 100 (file a.yaml, line 1)")
	has(t, e.Error(), "HOSTS[0]: must be at least 2 characters (file a.yaml, line 2)")
	e = loadErr[Config](t, config.Sources{Env: baseEnv, Args: []string{"-db-pool-max=0"}})
	has(t, e.Error(), "DB_POOL_MAX: expected an integer between 1 and 100 (flag -db-pool-max)")
}

type badRule struct {
	N int `env:"N" validate:"mx=3"`
}
type ruleOnDuration struct {
	T time.Duration `env:"T" validate:"min=1"`
}
type ruleOnSecret struct {
	S config.Secret `env:"S" validate:"min=8"`
}
type lengthMethod struct {
	N Name3 `env:"N"`
}
type Name3 string

func (Name3) Length() (min, max int) { return 3, 8 }

type requiredWord struct {
	N int `env:"N" validate:"required"`
}

func TestAMistakeInARuleTagIsAPanicWithTheCoresMessageAndTheFieldNamed(t *testing.T) {
	mustPanic(t, `field N: validate:"mx=3": mx is not a rule: did you mean max?`, func() { config.Load[badRule](config.Sources{}) })
	mustPanic(t, `field N: validate:"required": required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required`, func() { config.Load[requiredWord](config.Sources{}) })
	mustPanic(t, `field T is a time.Duration, whose bounds would be counted in nanoseconds`, func() { config.Load[ruleOnDuration](config.Sources{}) })
	mustPanic(t, `field S: validate:"min=8"`, func() { config.Load[ruleOnSecret](config.Sources{}) })
}

type withDefaultsMethod struct {
	A string `env:"A"`
}

func (withDefaultsMethod) Defaults() map[string]string { return nil }

func TestDomainMethodsLikeLengthAndDefaultsAreAcceptedOnSettingsTypes(t *testing.T) {
	if _, err := config.Load[lengthMethod](config.Sources{Env: []string{"N=abc"}}); err != nil {
		t.Fatalf("Length method caused refusal: %v", err)
	}
	if _, err := config.Load[withDefaultsMethod](config.Sources{Env: []string{"A=x"}}); err != nil {
		t.Fatalf("Defaults method caused refusal: %v", err)
	}
}

type documented struct {
	Listen string `env:"LISTEN" flag:"listen" default:":8080"`
	DB     documentedDB
	Old    bites.Opt[string] `env:"OLD"`
}
type documentedDB struct {
	URL config.Secret `env:"DB_URL" default:"postgres://x"`
}

// Descriptions is what bites-doc writes from the doc comments of the fields.
func (documented) Descriptions() map[string]string {
	return map[string]string{"Listen": "The address the app serves on.", "Old": "Use LISTEN."}
}
func (documented) DeprecatedFields() []string { return []string{"Old"} }
func (documentedDB) Descriptions() map[string]string {
	return map[string]string{"URL": "The Postgres URL."}
}

type staleDescription struct {
	N int `env:"N"`
}

func (staleDescription) Descriptions() map[string]string {
	return map[string]string{"Count": "How many."}
}

type staleDeprecated struct {
	N int `env:"N"`
}

func (staleDeprecated) DeprecatedFields() []string { return []string{"Count"} }

type wrongShapeDescriptions struct {
	N int `env:"N"`
}

func (wrongShapeDescriptions) Descriptions() map[string]any { return nil }

func TestAGeneratedDescriptionsMethodIsReadForTheUsageAndNeverChangesAValue(t *testing.T) {
	c := mustLoad[documented](t, config.Sources{Env: []string{"LISTEN=:9"}})
	if c.Listen != ":9" || c.DB.URL.Reveal() != "postgres://x" {
		t.Fatalf("%+v", c)
	}
	_, err := config.Load[documented](config.Sources{Args: []string{"-h"}})
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("%v", err)
	}
	has(t, err.Error(), "LISTEN: -listen, LISTEN (string, default :8080)\n      The address the app serves on.")
	has(t, err.Error(), "OLD: OLD (string, optional, deprecated)\n      Use LISTEN.")
	has(t, err.Error(), "DB_URL: DB_URL (bites.Secret, default [secret])\n      The Postgres URL.")
	if strings.Contains(err.Error(), "postgres://x") {
		t.Fatalf("a secret's default is masked in the usage: %s", err)
	}
}

func TestADescriptionsOrDeprecatedFieldsKeyThatNamesNoFieldIsRefusedAsStale(t *testing.T) {
	mustPanic(t, `staleDescription.Descriptions names "Count", which is no field of staleDescription: the generated file is stale; run bites-doc again`, func() { config.Load[staleDescription](config.Sources{}) })
	mustPanic(t, `staleDeprecated.DeprecatedFields names "Count", which is no field of staleDeprecated`, func() { config.Load[staleDeprecated](config.Sources{}) })
	mustPanic(t, "wrongShapeDescriptions has a Descriptions method that is not func() map[string]string, the shape bites-doc writes", func() { config.Load[wrongShapeDescriptions](config.Sources{}) })
}

type validated struct {
	Min int `env:"MIN"`
	Max int `env:"MAX"`
}

func (v *validated) Validate() error {
	var errs []error
	if v.Max < v.Min {
		errs = append(errs, bites.Invalid(&v.Max, "must not be below MIN"))
	}
	if v.Min < 0 {
		errs = append(errs, bites.InvalidAt("MIN", "must not be negative"))
	}
	return errors.Join(errs...)
}

func TestValidateOnTheRootRunsAfterDecodingAndItsInvalidIsListedWithTheOthers(t *testing.T) {
	mustLoad[validated](t, config.Sources{Env: []string{"MIN=1", "MAX=2"}})
	e := loadErr[validated](t, config.Sources{Env: []string{"MIN=-3", "MAX=-5"}})
	has(t, e.Error(), "MAX: must not be below MIN")
	has(t, e.Error(), "MIN: must not be negative")
	// a setting that did not decode stops Validate from running on a half-filled struct
	e = loadErr[validated](t, config.Sources{Env: []string{"MIN=x", "MAX=1"}})
	if len(e.Problems) != 1 {
		t.Fatal(e)
	}
}

type badValidateSig struct {
	A int `env:"A"`
}

func (*badValidateSig) Validate(x int) error { return nil }

type valueValidate struct {
	A int `env:"A"`
}

func (valueValidate) Validate() error { return nil }

type nestedV struct {
	In struct {
		A int `env:"A"`
	}
}
type holdsValidate struct {
	A int `env:"A"`
}

func (*holdsValidate) Validate() error { return nil }

type groupWithValidate struct {
	In holdsValidate
}

func TestAValidateOfAnotherShapeAndAValidateOnAGroupAreRefusedAtLoad(t *testing.T) {
	mustPanic(t, "badValidateSig has a Validate method, but it must be func() error", func() { config.Load[badValidateSig](config.Sources{}) })
	mustPanic(t, "valueValidate has a Validate method on its value receiver, which Load does not call; declare it on the pointer receiver", func() { config.Load[valueValidate](config.Sources{}) })
	mustPanic(t, "field In has a Validate method, which is never called; declare it on groupWithValidate", func() { config.Load[groupWithValidate](config.Sources{}) })
}

func TestSeveralWrongSettingsAreListedAtOnceInFieldOrderEachNamingKeyAndOrigin(t *testing.T) {
	e := loadErr[Config](t, config.Sources{Env: []string{"TIMEOUT=x", "DB_POOL_MAX=0"}})
	var keys []string
	for _, p := range e.Problems {
		keys = append(keys, p.Key)
	}
	if !reflect.DeepEqual(keys, []string{"TIMEOUT", "DB_URL", "DB_POOL_MAX", "PEERS"}) {
		t.Fatalf("%v\n%s", keys, e)
	}
	has(t, e.Error(), "config: 4 settings are wrong")
}

func TestMoreThanTwentyProblemsAreCutWithAnAndNMoreLine(t *testing.T) {
	e := loadErr[manyFields](t, config.Sources{})
	text := e.Error()
	has(t, text, "config: 25 settings are wrong")
	has(t, text, "and 5 more")
}

type manyFields struct {
	V0  int `env:"V0"`
	V1  int `env:"V1"`
	V2  int `env:"V2"`
	V3  int `env:"V3"`
	V4  int `env:"V4"`
	V5  int `env:"V5"`
	V6  int `env:"V6"`
	V7  int `env:"V7"`
	V8  int `env:"V8"`
	V9  int `env:"V9"`
	V10 int `env:"V10"`
	V11 int `env:"V11"`
	V12 int `env:"V12"`
	V13 int `env:"V13"`
	V14 int `env:"V14"`
	V15 int `env:"V15"`
	V16 int `env:"V16"`
	V17 int `env:"V17"`
	V18 int `env:"V18"`
	V19 int `env:"V19"`
	V20 int `env:"V20"`
	V21 int `env:"V21"`
	V22 int `env:"V22"`
	V23 int `env:"V23"`
	V24 int `env:"V24"`
}

func TestTheErrorIsFoundWithErrorsAsAndListsProblemsWithKeyOriginAndMessage(t *testing.T) {
	_, err := config.Load[Config](src("TIMEOUT=x"))
	var ce *config.Error
	if !errors.As(fmt.Errorf("start: %w", err), &ce) || len(ce.Problems) != 1 {
		t.Fatalf("%v", err)
	}
	p := ce.Problems[0]
	if p.Key != "TIMEOUT" || p.Origin != "env TIMEOUT" || p.Message != "expected a duration such as 5s or 1m30s" {
		t.Fatalf("%+v", p)
	}
}

func TestAPasswordPastedIntoANumbersVariableNeverReachesTheError(t *testing.T) {
	e := loadErr[Config](t, src("DB_POOL_MAX=hunter2", "TIMEOUT=hunter2"))
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatal(e)
	}
	has(t, e.Error(), "DB_POOL_MAX: expected an integer (env DB_POOL_MAX)")
}

func TestAnUnknownKeyInAFileIsRefusedWithItsLineAndANearOneIsSuggested(t *testing.T) {
	s := src()
	s.Files = []config.File{{FS: files(map[string]string{"a.yaml": "listen: ':1'\nlisen: ':2'\nrandom: x\n"}), Name: "a.yaml"}}
	e := loadErr[Config](t, s)
	has(t, e.Error(), "lisen: unknown setting (file a.yaml, line 2); did you mean listen?")
	has(t, e.Error(), "random: unknown setting (file a.yaml, line 3)")
}

func TestAVariableNoFieldNamesIsNotASettingAndIsNotRead(t *testing.T) {
	mustLoad[Config](t, src("PATH=/bin", "HOME=/root", "LISTN=:9"))
}

func TestAnUnknownFlagIsRefusedInTheSameListAsTheOthers(t *testing.T) {
	s := src("TIMEOUT=x")
	s.Args = []string{"-lisen=:9", "-zzz", "positional"}
	e := loadErr[Config](t, s)
	has(t, e.Error(), "TIMEOUT: expected a duration")
	has(t, e.Error(), "-lisen: unknown setting (flag); did you mean -listen?")
	has(t, e.Error(), "-zzz: unknown setting (flag)")
}

type noFlags struct {
	Listen string `env:"LISTEN" default:":8080"`
}

func TestTheArgumentsAreNotLoadsWhenNoFieldHasAFlagSoASubcommandOrATestFlagIsNotAMistake(t *testing.T) {
	for _, args := range [][]string{{"serve"}, {"serve", "-listen=:9"}, {"-test.v", "-test.run=X"}, {"-h"}} {
		c := mustLoad[noFlags](t, config.Sources{Args: args})
		if c.Listen != ":8080" {
			t.Fatalf("%v: %+v", args, c)
		}
	}
}

func TestAWordThatIsNotAFlagIsTheProgramsOwnWhenSomeFieldHasAFlag(t *testing.T) {
	s := src()
	s.Args = []string{"serve", "-listen=:9", "--", "-extra", "rest"}
	if c := mustLoad[Config](t, s); c.Listen != ":9" {
		t.Fatalf("%+v", c)
	}
	s.Args = []string{"serve", "-nope"}
	has(t, loadErr[Config](t, s).Error(), "-nope: unknown setting (flag)")
}

func TestAFlagGivenTwiceAndAFlagWithNoValueAreRefused(t *testing.T) {
	s := src()
	s.Args = []string{"-listen=:1", "--listen", ":2", "-db-pool-max"}
	e := loadErr[Config](t, s)
	has(t, e.Error(), "LISTEN: given twice; give it once (flag -listen)")
	has(t, e.Error(), "DB_POOL_MAX: needs a value (flag -db-pool-max)")
}

func TestABoolFlagNeedsNoValue(t *testing.T) {
	type S struct {
		RO bool `flag:"read-only"`
	}
	if !mustLoad[S](t, config.Sources{Args: []string{"-read-only"}}).RO {
		t.Fatal("-read-only")
	}
	if mustLoad[S](t, config.Sources{Args: []string{"-read-only=false"}}).RO {
		t.Fatal("-read-only=false")
	}
}

func TestASliceIsAnArrayInAFileAndCommaSeparatedInTheEnvironmentAndAFlag(t *testing.T) {
	type S struct {
		Peers []string `env:"PEERS" flag:"peers"`
		Ports []int    `env:"PORTS"`
	}
	file := config.File{FS: files(map[string]string{"a.yaml": "peers: [a, b]\nports: [1, 2]\n"}), Name: "a.yaml"}
	c := mustLoad[S](t, config.Sources{Files: []config.File{file}})
	if !reflect.DeepEqual(c.Peers, []string{"a", "b"}) || !reflect.DeepEqual(c.Ports, []int{1, 2}) {
		t.Fatalf("%+v", c)
	}
	c = mustLoad[S](t, config.Sources{Env: []string{"PEERS=x, y", "PORTS=3"}, Files: []config.File{file}})
	if !reflect.DeepEqual(c.Peers, []string{"x", "y"}) || !reflect.DeepEqual(c.Ports, []int{3}) {
		t.Fatalf("%+v", c)
	}
	c = mustLoad[S](t, config.Sources{Args: []string{"-peers", "p,q"}, Files: []config.File{file}})
	if !reflect.DeepEqual(c.Peers, []string{"p", "q"}) {
		t.Fatalf("%+v", c)
	}
	e := loadErr[S](t, config.Sources{Env: []string{"PEERS=a", "PORTS=1,x"}})
	has(t, e.Error(), "PORTS[1]: expected an integer; an element cannot contain a comma here, a list of such values is set in a file (env PORTS)")
}

func TestAnOptOfAListIsAbsentWhenNothingSetsItAndFilledFromTheEnvironmentAFlagAndAFile(t *testing.T) {
	type S struct {
		Nets  bites.Opt[[]netip.Prefix] `env:"NETS" flag:"nets" validate:"min=1"`
		Names bites.Opt[[]string]       `env:"NAMES"`
	}
	c := mustLoad[S](t, config.Sources{})
	if _, ok := c.Nets.Get(); ok {
		t.Fatalf("an unset Opt of a list is absent: %+v", c.Nets)
	}
	c = mustLoad[S](t, config.Sources{Env: []string{"NETS=10.0.0.0/8, 192.168.0.0/16"}})
	if v, ok := c.Nets.Get(); !ok || len(v) != 2 || v[1] != netip.MustParsePrefix("192.168.0.0/16") {
		t.Fatalf("%+v", c.Nets)
	}
	c = mustLoad[S](t, config.Sources{Args: []string{"-nets", "10.1.0.0/16"}, Env: []string{"NETS=10.0.0.0/8"}})
	if v, _ := c.Nets.Get(); len(v) != 1 || v[0] != netip.MustParsePrefix("10.1.0.0/16") {
		t.Fatalf("a flag beats the environment: %+v", c.Nets)
	}
	file := config.File{FS: files(map[string]string{"a.yaml": "names: [a, b]\nnets: [10.0.0.0/8]\n"}), Name: "a.yaml"}
	c = mustLoad[S](t, config.Sources{Files: []config.File{file}})
	if v, ok := c.Names.Get(); !ok || !reflect.DeepEqual(v, []string{"a", "b"}) {
		t.Fatalf("%+v", c.Names)
	}
	c = mustLoad[S](t, config.Sources{Env: []string{"NAMES="}})
	if v, ok := c.Names.Get(); !ok || len(v) != 0 {
		t.Fatalf("an empty value is a present, empty list: %+v", c.Names)
	}
	e := loadErr[S](t, config.Sources{Env: []string{"NETS=10.0.0.0/8,nowhere"}})
	has(t, e.Error(), "NETS[1]")
}

func TestARuleOnAnOptOfAListIsHeldWhenTheListIsPresent(t *testing.T) {
	type S struct {
		Ports bites.Opt[[]int] `env:"PORTS" validate:"min=1,max=2"`
	}
	if _, ok := mustLoad[S](t, config.Sources{}).Ports.Get(); ok {
		t.Fatal("absent")
	}
	e := loadErr[S](t, config.Sources{Env: []string{"PORTS=1,2,3"}})
	has(t, e.Error(), "PORTS")
	mustPanic(t, `field Ports: default:"1": a default removes the absence an Opt exists to report`, func() {
		type D struct {
			Ports bites.Opt[[]int] `env:"PORTS" default:"1"`
		}
		config.Load[D](config.Sources{})
	})
}

type Host struct {
	Name string
	Port bites.Opt[int]
}
type Complex struct {
	Labels map[string]string `env:"LABELS"`
	Hosts  []Host            `env:"HOSTS" validate:"min=1"`
}

func TestAMapAndAListOfStructsAreReadFromAFileOnlyAndTheEnvironmentSaysSo(t *testing.T) {
	text := "labels:\n  team: core\n  tier: '1'\nhosts:\n  - name: a\n    port: 80\n  - name: b\n"
	file := config.File{FS: files(map[string]string{"a.yaml": text}), Name: "a.yaml"}
	c := mustLoad[Complex](t, config.Sources{Files: []config.File{file}})
	if c.Labels["team"] != "core" || len(c.Hosts) != 2 || c.Hosts[0].Port.Or(0) != 80 || c.Hosts[1].Name != "b" {
		t.Fatalf("%+v", c)
	}
	e := loadErr[Complex](t, config.Sources{Env: []string{"LABELS=a=b"}, Files: []config.File{file}})
	has(t, e.Error(), `LABELS: a map or a list of structs is read from a file only; set "labels" in a JSON or YAML file (env LABELS)`)
	bad := config.File{FS: files(map[string]string{"a.yaml": "labels: {a: b}\nhosts:\n  - port: x\n    nme: q\n"}), Name: "a.yaml"}
	e = loadErr[Complex](t, config.Sources{Files: []config.File{bad}})
	has(t, e.Error(), "HOSTS[0].name: missing (file a.yaml, line 3)")
	has(t, e.Error(), "HOSTS[0].port: expected an integer (file a.yaml, line 3)")
	has(t, e.Error(), "HOSTS[0].nme: unknown setting (file a.yaml, line 4); did you mean HOSTS[0].name?")
	empty := config.File{FS: files(map[string]string{"a.yaml": "labels: {}\nhosts: []\n"}), Name: "a.yaml"}
	has(t, loadErr[Complex](t, config.Sources{Files: []config.File{empty}}).Error(), "HOSTS: must have at least 1 item (file a.yaml, line 2)")
}

type ruleInElement struct {
	Hosts []struct {
		Name string `validate:"min=1"`
	} `env:"HOSTS"`
}

func TestARuleTagInsideAMapOrAListOfStructsIsRefusedBecauseNothingChecksIt(t *testing.T) {
	mustPanic(t, "field Hosts.Name is inside a map or a list of structs, whose members no rule tag checks", func() { config.Load[ruleInElement](config.Sources{}) })
}

type withPtr struct {
	Trace *string `env:"T"`
}
type withConn struct {
	Conn fmt.Stringer `env:"C"`
}
type withUnexported struct {
	Name  string `env:"N"`
	cache string
}
type withChan struct {
	C chan int `env:"C"`
}
type withNull struct {
	N bites.Null[string] `env:"N"`
}

func TestAPointerAnInterfaceAChannelAndAnUnexportedFieldArePanicsAtLoad(t *testing.T) {
	mustPanic(t, "config.Load[withPtr]: field Trace is a *string; use bites.Opt[string] for a setting that may be missing", func() { config.Load[withPtr](config.Sources{}) })
	mustPanic(t, "config.Load[withConn]: field Conn has type fmt.Stringer, which cannot be read from text; use a string and open it in main", func() { config.Load[withConn](config.Sources{}) })
	mustPanic(t, "config.Load[withUnexported]: field cache is unexported, so no origin can fill it; export it or move it out of withUnexported", func() { config.Load[withUnexported](config.Sources{}) })
	mustPanic(t, "field C has type chan int, which cannot be read from text", func() { config.Load[withChan](config.Sources{}) })
	mustPanic(t, "field N has type bites.Null[string], which cannot be read from text", func() { config.Load[withNull](config.Sources{}) })
	mustPanic(t, "config.Load[int]: the type is a int; settings are a struct", func() { config.Load[int](config.Sources{}) })
}

type secrets struct {
	Name string        `env:"NAME"`
	Key  config.Secret `env:"KEY"`
}

func TestASecretPrintsMaskedInPrintfSlogAndJSONAndRevealsOnlyThroughReveal(t *testing.T) {
	c := mustLoad[secrets](t, config.Sources{Env: []string{"NAME=n", "KEY=hunter2"}})
	var buf bytes.Buffer
	slog.New(slog.NewTextHandler(&buf, nil)).Info("cfg", "cfg", c, "key", c.Key)
	j, _ := json.Marshal(c)
	all := fmt.Sprintf("%v|%+v|%#v|%s|%q|%d", c, c, c, c.Key, c.Key, c.Key) + buf.String() + string(j)
	if strings.Contains(all, "hunter2") || !strings.Contains(all, "[secret]") {
		t.Fatal(all)
	}
	if c.Key.Reveal() != "hunter2" {
		t.Fatal("Reveal")
	}
	var b bites.Secret = c.Key // config.Secret is the core's type
	_ = b
}

type sessionSettings struct {
	Key bites.Key `env:"SESSION_KEY"`
}

func TestABitesKeyIsFilledFromHexOrBase64AndAWrongOneIsRefusedNamingTheSetting(t *testing.T) {
	hex := strings.Repeat("0123456789abcdef", 4)
	c := mustLoad[sessionSettings](t, config.Sources{Env: []string{"SESSION_KEY=" + hex}})
	want, err := bites.ParseKey(hex)
	if err != nil || c.Key != want {
		t.Fatalf("hex: %v", err)
	}
	b64 := "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA="
	c = mustLoad[sessionSettings](t, config.Sources{Env: []string{"SESSION_KEY=" + b64}})
	if want, _ = bites.ParseKey(b64); c.Key != want {
		t.Fatal("base64")
	}
	for name, v := range map[string]string{"short": "abcd", "zeros": strings.Repeat("0", 64), "empty": ""} {
		e := loadErr[sessionSettings](t, config.Sources{Env: []string{"SESSION_KEY=" + v}})
		has(t, e.Error(), "SESSION_KEY: ")
		has(t, e.Error(), "(env SESSION_KEY)")
		if v != "" && strings.Contains(e.Error(), v) {
			t.Fatalf("%s: the error holds the value:\n%s", name, e)
		}
	}
	has(t, loadErr[sessionSettings](t, config.Sources{}).Error(), "SESSION_KEY: missing; set SESSION_KEY")
	if strings.Contains(fmt.Sprintf("%v %#v %x", c.Key, c.Key, c.Key), "0102") {
		t.Fatal("a Key printed its bytes")
	}
}

type secretAndFlag struct {
	Key  config.Secret `env:"KEY"`
	Name string        `env:"NAME" flag:"name"`
}

func TestASecretHasNoFlagSoItsNameOnTheCommandLineIsAnUnknownFlagWithoutItsValue(t *testing.T) {
	e := loadErr[secretAndFlag](t, config.Sources{Env: []string{"NAME=n", "KEY=k"}, Args: []string{"-key=postgres://u:hunter2@h/d"}})
	has(t, e.Error(), "-key: unknown setting (flag)")
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatal(e)
	}
}

func TestAFileVariableIsRefusedNamingTheWayOutBecauseLoadReadsNoPathOfTheEnvironment(t *testing.T) {
	e := loadErr[secrets](t, config.Sources{Env: []string{"NAME=n", "KEY_FILE=/run/secrets/key"}})
	has(t, e.Error(), "KEY: KEY_FILE names a file, which Load does not read without Sources.SecretFiles: set Sources.SecretFiles, put the value in KEY, or in a dotenv file given as a File (env KEY_FILE)")
	if strings.Contains(e.Error(), "/run/secrets") {
		t.Fatalf("the path is printed:\n%s", e)
	}
}

type fileNamedSettings struct {
	Log     string        `env:"LOG"`
	LogFile string        `env:"LOG_FILE"`
	Key     config.Secret `env:"KEY"`
	KeyFile string        `env:"KEY_FILE" default:""`
}

type plainWithFileVariable struct {
	Cert string `env:"SSL_CERT"`
}

func TestAFileVariableThatAFieldDeclaresIsASettingAndOneForAPlainFieldIsNotRefused(t *testing.T) {
	c := mustLoad[fileNamedSettings](t, config.Sources{Env: []string{"LOG=a", "LOG_FILE=/var/log/x", "KEY=k", "KEY_FILE=/run/key"}})
	if c.LogFile != "/var/log/x" || c.KeyFile != "/run/key" || c.Key.Reveal() != "k" {
		t.Fatalf("%+v", c)
	}
	c2 := mustLoad[plainWithFileVariable](t, config.Sources{Env: []string{"SSL_CERT=c", "SSL_CERT_FILE=/etc/ssl/cert.pem"}})
	if c2.Cert != "c" {
		t.Fatalf("%+v", c2)
	}
}

type secretWithDefault struct {
	Token config.Secret `env:"TOKEN" default:"changeme"`
}

func TestTheUsageMasksTheDefaultOfASecret(t *testing.T) {
	_, err := config.Load[secretWithDefault](config.Sources{Args: []string{"-h"}})
	if err != nil {
		t.Fatalf("a struct with no flag does not read the arguments: %v", err)
	}
	type withFlag struct {
		Token config.Secret `env:"TOKEN" default:"changeme"`
		N     int           `flag:"n" default:"1"`
	}
	_, err = config.Load[withFlag](config.Sources{Args: []string{"-h"}})
	has(t, err.Error(), "TOKEN: TOKEN (bites.Secret, default [secret])")
	if strings.Contains(err.Error(), "changeme") {
		t.Fatal("the usage holds a secret default")
	}
}

func TestHelpReturnsAnErrorForWhichErrorsIsFlagErrHelpHoldsAndListsEverySettingItsWaysAndItsDefault(t *testing.T) {
	s := src()
	s.Args = []string{"-h"}
	s.Files = []config.File{{FS: files(nil), Name: "a.yaml", Optional: true}}
	_, err := config.Load[Config](s)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("%v", err)
	}
	for _, want := range []string{
		`LISTEN: -listen, LISTEN, "listen" in a file (string, default :8080)`,
		`DB_URL: DB_URL, "db_url" in a file (`,
		`DB_POOL_MAX: -db-pool-max, DB_POOL_MAX, "db_pool_max" in a file (integer, required) e.g. 20`,
		`PEERS: PEERS, "peers" in a file (list of string, required)`,
		`TRACE: TRACE, "trace" in a file (string, optional)`,
		`TIMEOUT: TIMEOUT, "timeout" in a file (duration, default 5s)`,
	} {
		has(t, err.Error(), want)
	}
	if strings.Contains(err.Error(), "postgres") {
		t.Fatal("the usage holds a value")
	}
}

func TestLoadReadsNoEnvironmentVariableAndNoProcessArguments(t *testing.T) {
	t.Setenv("LISTEN", ":7")
	t.Setenv("DB_URL", "x")
	c := mustLoad[Config](t, src())
	if c.Listen != ":8080" || c.DB.URL.Reveal() != "postgres://u:p@h/d" {
		t.Fatalf("the process environment was read: %+v", c)
	}
}

func TestTheModuleReadsTheCoresInternalPackageInOneFileOnly(t *testing.T) {
	// ADR 0070 asks a module to use the exported API; the rule tags are not exported yet, so the
	// import is held to corewire.go, the one file to change the day they are.
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") || e.Name() == "corewire.go" {
			continue
		}
		b, _ := os.ReadFile(e.Name())
		if strings.Contains(string(b), "bites/internal") {
			t.Errorf("%s imports the core's internal package; only corewire.go may", e.Name())
		}
	}
}

func TestProcessIsTheEnvironmentAndTheArgumentsOfTheProgramAndNoFile(t *testing.T) {
	t.Setenv("CONFIG_TEST_PROCESS", "yes")
	p := config.Process()
	if !reflect.DeepEqual(p.Args, os.Args[1:]) || len(p.Files) != 0 {
		t.Fatalf("%+v", p)
	}
	found := false
	for _, kv := range p.Env {
		found = found || kv == "CONFIG_TEST_PROCESS=yes"
	}
	if !found {
		t.Fatal("Process does not hold the environment")
	}
	type S struct {
		V string `env:"CONFIG_TEST_PROCESS"`
	}
	if mustLoad[S](t, p).V != "yes" { // the arguments of the test binary are not Load's: no field has a flag
		t.Fatal("Load does not read what Process gave")
	}
}

func TestTwoLoadsInParallelDoNotShareState(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := fmt.Sprintf(":%d", 9000+i)
			c, err := config.Load[Config](src("LISTEN=" + v))
			if err != nil || c.Listen != v {
				t.Errorf("%d: %q %v", i, c.Listen, err)
			}
		}()
	}
	wg.Wait()
}

func TestAnOptIsFilledThroughSetAndTheCoreReadsItBack(t *testing.T) {
	c := mustLoad[struct {
		N bites.Opt[int] `env:"N"`
	}](t, config.Sources{Env: []string{"N=0"}})
	if v, ok := c.N.Get(); !ok || v != 0 {
		t.Fatalf("%v %v", v, ok)
	}
}

func TestAFileWithANilFSOrANameOfAnotherKindIsAPanicNamingTheCall(t *testing.T) {
	mustPanic(t, `Files[0] (".env") has a nil FS; pass os.DirFS(dir) or an fstest.MapFS`, func() { config.Load[Config](config.Sources{Files: []config.File{{Name: ".env"}}}) })
	mustPanic(t, `Files[0] is "app.toml", which is neither a dotenv file`, func() {
		config.Load[Config](config.Sources{Files: []config.File{{FS: files(nil), Name: "app.toml"}}})
	})
	mustPanic(t, `Files[0] is "/etc/app.yaml", which is not a path inside the FS`, func() {
		config.Load[Config](config.Sources{Files: []config.File{{FS: files(nil), Name: "/etc/app.yaml"}}})
	})
}

func TestASyntaxErrorInAFileIsOneErrorNamingTheFileAndTheLine(t *testing.T) {
	for name, text := range map[string]string{"a.json": "{\n\"a\": 1,\n x}", "a.yaml": "a: 1\nb: [\n"} {
		e := loadErr[struct {
			A int `env:"A"`
		}](t, config.Sources{Files: []config.File{{FS: files(map[string]string{name: text}), Name: name}}})
		var got config.Problem
		for _, p := range e.Problems {
			if p.Key == name {
				got = p
			}
		}
		if !strings.HasPrefix(got.Origin, "file "+name+", line ") || !strings.Contains(got.Message, "not valid") {
			t.Fatalf("%+v", e.Problems)
		}
	}
}

type probeSettings struct {
	N int `env:"N"`
}

func TestTheModuleReadsRulesWithTheCoresOwnParser(t *testing.T) {
	// A refusal of the core's parser reaches Load unchanged, which is how one rule language holds
	// for an Input and for settings.
	type S struct {
		N int `env:"N" validate:"gte=1"`
	}
	mustPanic(t, "gte is not a rule bites reads: bites bounds are inclusive and have one word each: write min=1", func() { config.Load[S](config.Sources{}) })
}

func TestAnUnsignedSettingIsHeldToItsRules(t *testing.T) {
	type limits struct {
		Port    uint16 `env:"PORT" validate:"min=1,max=1000"`
		Workers uint   `env:"WORKERS" validate:"multipleof=4" default:"8"`
		Mode    uint8  `env:"MODE" validate:"oneof=1 2"`
	}
	s := config.Sources{Env: []string{"PORT=80", "MODE=2"}}
	// CI also runs this module against the core its go.mod pins, which may be older.
	refused := func() (r any) {
		defer func() { r = recover() }()
		_, _ = config.Load[limits](s)
		return nil
	}()
	if strings.Contains(fmt.Sprint(refused), "an unsigned integer") {
		t.Skip("the pinned core takes no rule on an unsigned integer")
	}
	got := mustLoad[limits](t, s)
	if got.Port != 80 || got.Workers != 8 || got.Mode != 2 {
		t.Fatalf("loaded %+v", got)
	}
	msg := loadErr[limits](t, config.Sources{Env: []string{"PORT=1001", "WORKERS=6", "MODE=3"}}).Error()
	has(t, msg, "expected an integer between 1 and 1000")
	has(t, msg, "expected a multiple of 4")
	has(t, msg, "expected one of: 1, 2")
}

type NestedConnOpts struct {
	MaxIdle int `env:"DATABASE_MAX_IDLE" default:"2"`
}

type nestedSettings struct {
	Listen   string `env:"LISTEN" default:":8080"`
	Database struct {
		NestedConnOpts
		URL      bites.Secret      `env:"DATABASE_URL"`
		PoolMax  int               `env:"DATABASE_POOL_MAX" default:"10" validate:"min=1,max=100"`
		ReadOnly bool              `env:"DATABASE_READ_ONLY" default:"false"`
		Peers    []string          `env:"DATABASE_PEERS" default:"a:1"`
		Trace    bites.Opt[string] `env:"DATABASE_TRACE"`
		TLS      struct {
			Enabled bool `env:"DATABASE_TLS_ENABLED" default:"false"`
		}
	}
}

func TestNestedYAMLAndJSONMatchTheStructHierarchyAlongsideFlatKeys(t *testing.T) {
	yamlText := `listen: ":9090"
database:
  url: "postgres://u:p@h/d"
  pool_max: 25
  read_only: true
  max_idle: 5
  peers:
    - "p1:5432"
    - "p2:5432"
  trace: "sql"
  tls:
    enabled: true
`
	c := mustLoad[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": yamlText}), Name: "app.yaml"}},
	})
	if c.Listen != ":9090" || c.Database.URL.Reveal() != "postgres://u:p@h/d" || c.Database.PoolMax != 25 || !c.Database.ReadOnly || c.Database.MaxIdle != 5 || !reflect.DeepEqual(c.Database.Peers, []string{"p1:5432", "p2:5432"}) || c.Database.Trace.Or("") != "sql" || !c.Database.TLS.Enabled {
		t.Fatalf("yaml nested: %+v", c)
	}

	jsonText := `{"listen": ":7070", "database": {"url": "postgres://j", "pool_max": 30, "tls": {"enabled": true}}}`
	c = mustLoad[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.json": jsonText}), Name: "app.json"}},
	})
	if c.Listen != ":7070" || c.Database.URL.Reveal() != "postgres://j" || c.Database.PoolMax != 30 || !c.Database.TLS.Enabled {
		t.Fatalf("json nested: %+v", c)
	}

	// Flat keys continue to work for the same struct, and mixed flat + nested for distinct fields work.
	mixed := "database_url: postgres://flat\ndatabase:\n  pool_max: 40\n"
	c = mustLoad[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": mixed}), Name: "app.yaml"}},
	})
	if c.Database.URL.Reveal() != "postgres://flat" || c.Database.PoolMax != 40 {
		t.Fatalf("mixed distinct: %+v", c)
	}

	// A later file may override an earlier file regardless of whether either uses flat or nested form.
	fsys := files(map[string]string{
		"base.yaml":  "database:\n  url: postgres://base\n  pool_max: 10\n",
		"local.yaml": "database_pool_max: 50\n",
	})
	c = mustLoad[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: fsys, Name: "base.yaml"}, {FS: fsys, Name: "local.yaml"}},
	})
	if c.Database.URL.Reveal() != "postgres://base" || c.Database.PoolMax != 50 {
		t.Fatalf("layer override: %+v", c)
	}
}

func TestFlatAndNestedKeysForTheSameSettingInOneFileAreRefusedNamingBoth(t *testing.T) {
	conflict := "database_url: postgres://flat\ndatabase:\n  url: postgres://nested\n"
	e := loadErr[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": conflict}), Name: "app.yaml"}},
	})
	has(t, e.Error(), `DATABASE_URL: set by both "database_url" (line 1) and "database.url" (line 3); set one (file app.yaml, line 3)`)
	if strings.Contains(e.Error(), "missing") {
		t.Fatalf("conflicted field must not also be reported missing:\n%s", e)
	}

	// Still refused even when the environment provides DATABASE_URL.
	e = loadErr[nestedSettings](t, config.Sources{
		Env:   []string{"DATABASE_URL=postgres://env"},
		Files: []config.File{{FS: files(map[string]string{"app.yaml": conflict}), Name: "app.yaml"}},
	})
	has(t, e.Error(), `DATABASE_URL: set by both "database_url" (line 1) and "database.url" (line 3); set one (file app.yaml, line 3)`)
}

func TestUnknownKeysAndNonObjectValuesInNestedGroupsAreRefused(t *testing.T) {
	badUnknown := "database:\n  url: postgres://a\n  typo: 1\n  pol_max: 20\n  tls:\n    enbled: true\n"
	e := loadErr[nestedSettings](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": badUnknown}), Name: "app.yaml"}},
	})
	has(t, e.Error(), "database.typo: unknown setting (file app.yaml, line 3)")
	has(t, e.Error(), "database.pol_max: unknown setting (file app.yaml, line 4); did you mean database.pool_max?")
	has(t, e.Error(), "database.tls.enbled: unknown setting (file app.yaml, line 6); did you mean database.tls.enabled?")

	badScalar := "database: postgres://a\n"
	e = loadErr[nestedSettings](t, config.Sources{
		Env:   []string{"DATABASE_URL=postgres://env"},
		Files: []config.File{{FS: files(map[string]string{"app.yaml": badScalar}), Name: "app.yaml"}},
	})
	has(t, e.Error(), "database: expected an object, not a value (file app.yaml, line 1)")

	badList := "database:\n  tls:\n    - true\n"
	e = loadErr[nestedSettings](t, config.Sources{
		Env:   []string{"DATABASE_URL=postgres://env"},
		Files: []config.File{{FS: files(map[string]string{"app.yaml": badList}), Name: "app.yaml"}},
	})
	has(t, e.Error(), "database.tls: expected an object, not a list (file app.yaml, line 3)")

	nearGroup := "databas:\n  url: postgres://a\n"
	e = loadErr[nestedSettings](t, config.Sources{
		Env:   []string{"DATABASE_URL=postgres://env"},
		Files: []config.File{{FS: files(map[string]string{"app.yaml": nearGroup}), Name: "app.yaml"}},
	})
	has(t, e.Error(), "databas: unknown setting (file app.yaml, line 1); did you mean database?")
}

func TestMapsAndSlicesOfStructsInsideNestedGroupsAreDistinguishedFromGroupObjects(t *testing.T) {
	type S struct {
		Labels   map[string]string `env:"LABELS"`
		Database struct {
			URL    string            `env:"DB_URL"`
			Labels map[string]string `env:"DB_LABELS"`
			Hosts  []Host            `env:"DB_HOSTS" validate:"min=1"`
		}
	}
	yamlText := `labels:
  env: prod
database:
  url: postgres://db
  labels:
    team: core
    tier: "1"
  hosts:
    - name: primary
      port: 5432
    - name: replica
`
	c := mustLoad[S](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": yamlText}), Name: "app.yaml"}},
	})
	if c.Labels["env"] != "prod" || c.Database.URL != "postgres://db" || c.Database.Labels["team"] != "core" || len(c.Database.Hosts) != 2 || c.Database.Hosts[0].Port.Or(0) != 5432 || c.Database.Hosts[1].Name != "replica" {
		t.Fatalf("%+v", c)
	}

	// Conflict between flat map key and nested map key in the same file is refused.
	conflict := "labels: {env: prod}\ndb_labels: {a: b}\ndatabase:\n  url: postgres://db\n  labels: {c: d}\n  hosts: [{name: primary}]\n"
	e := loadErr[S](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": conflict}), Name: "app.yaml"}},
	})
	has(t, e.Error(), `DB_LABELS: set by both "db_labels" (line 2) and "database.labels" (line 5); set one (file app.yaml, line 5)`)
}

type groupCollidesWithField struct {
	DBName string `env:"DB"`
	DB     struct {
		URL string `env:"DB_URL"`
	}
}

type dupNestedField struct {
	DB struct {
		URL string `env:"DB_URL"`
		Url string `env:"DB_URL_2"`
	}
}

func TestCollidingGroupAndFieldFileKeysArePanicsAtLoad(t *testing.T) {
	mustPanic(t, `DBName and the group DB are both the key "db" of a JSON or YAML file`, func() {
		config.Load[groupCollidesWithField](config.Sources{})
	})
	mustPanic(t, `DB.URL and DB.Url are both the nested key "db.url" of a JSON or YAML file`, func() {
		config.Load[dupNestedField](config.Sources{})
	})
}

func TestPrefixedEnvRootFieldsAcceptSnakeCaseNamesBesideNestedGroups(t *testing.T) {
	type prefixed struct {
		Listen   string `env:"ATHENA_LISTEN" default:":8080"`
		LogLevel string `env:"ATHENA_LOG_LEVEL" default:"info"`
		Database struct {
			PoolMax int `env:"ATHENA_DATABASE_POOL_MAX" default:"10"`
		}
	}

	// Unprefixed snake-case root keys work alongside nested group keys in YAML and JSON.
	yamlText := "listen: \":7000\"\nlog_level: debug\ndatabase:\n  pool_max: 5\n"
	c := mustLoad[prefixed](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": yamlText}), Name: "app.yaml"}},
	})
	if c.Listen != ":7000" || c.LogLevel != "debug" || c.Database.PoolMax != 5 {
		t.Fatalf("yaml root snake-case: %+v", c)
	}

	jsonText := `{"listen": ":7001", "database": {"pool_max": 7}}`
	c = mustLoad[prefixed](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.json": jsonText}), Name: "app.json"}},
	})
	if c.Listen != ":7001" || c.Database.PoolMax != 7 {
		t.Fatalf("json root snake-case: %+v", c)
	}

	// Flat prefixed keys still work and layer across files with snake-case root keys.
	fsys := files(map[string]string{
		"base.yaml":  "listen: \":7000\"\n",
		"local.yaml": "athena_listen: \":9000\"\n",
	})
	c = mustLoad[prefixed](t, config.Sources{
		Files: []config.File{{FS: fsys, Name: "base.yaml"}, {FS: fsys, Name: "local.yaml"}},
	})
	if c.Listen != ":9000" {
		t.Fatalf("layered override: %+v", c)
	}

	// Setting both the flat key and the snake-case root key in the same file is refused.
	conflict := "athena_listen: \":7000\"\nlisten: \":8000\"\n"
	e := loadErr[prefixed](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": conflict}), Name: "app.yaml"}},
	})
	has(t, e.Error(), `ATHENA_LISTEN: set by both "athena_listen" (line 1) and "listen" (line 2); set one (file app.yaml, line 2)`)

	// A typo suggests the snake-case root key.
	typo := "lisen: \":7000\"\n"
	e = loadErr[prefixed](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": typo}), Name: "app.yaml"}},
	})
	has(t, e.Error(), `lisen: unknown setting (file app.yaml, line 1); did you mean listen?`)

	// A root field whose snake-case name collides with another field's flat key keeps the flat key
	// owner unambiguous and does not panic.
	type colliding struct {
		Other  string `env:"LISTEN" default:"other"`
		Listen string `env:"APP_LISTEN" default:"app"`
	}
	cc := mustLoad[colliding](t, config.Sources{
		Files: []config.File{{FS: files(map[string]string{"app.yaml": "listen: from-flat\napp_listen: from-app\n"}), Name: "app.yaml"}},
	})
	if cc.Other != "from-flat" || cc.Listen != "from-app" {
		t.Fatalf("colliding root alias: %+v", cc)
	}
}

func TestSecretFilesReadsEnvFileVariablesForSecretAndKeyAndTrimsOneTrailingNewline(t *testing.T) {
	hexKey := strings.Repeat("0123456789abcdef", 4)
	type S struct {
		DBURL      bites.Secret `env:"DATABASE_URL"`
		SessionKey bites.Key    `env:"SESSION_KEY"`
		PEM        bites.Secret `env:"TLS_KEY"`
		Listen     string       `env:"LISTEN" default:":8080"`
	}
	secretFS := fstest.MapFS{
		"run/secrets/db_url":      {Data: []byte("postgres://u:hunter2@h/d\n")},
		"run/secrets/session_key": {Data: []byte(hexKey + "\r\n")},
		"tls_key":                 {Data: []byte("line1\nline2\n\n")},
	}
	// Leading slash works (os.DirFS("/") + Docker /run/secrets/...), and relative path works (os.DirFS("/run/secrets") + name).
	c := mustLoad[S](t, config.Sources{
		Env: []string{
			"DATABASE_URL_FILE=/run/secrets/db_url",
			"SESSION_KEY_FILE=/run/secrets/session_key",
			"TLS_KEY_FILE=tls_key",
		},
		Files:       []config.File{{FS: files(map[string]string{"app.yaml": "database_url: postgres://from-file\n"}), Name: "app.yaml"}},
		SecretFiles: secretFS,
	})
	if c.DBURL.Reveal() != "postgres://u:hunter2@h/d" {
		t.Fatalf("DBURL = %q", c.DBURL.Reveal())
	}
	wantKey, _ := bites.ParseKey(hexKey)
	if c.SessionKey != wantKey {
		t.Fatalf("SessionKey mismatch")
	}
	if c.PEM.Reveal() != "line1\nline2\n" {
		t.Fatalf("expected only one trailing newline trimmed, got %q", c.PEM.Reveal())
	}
}

func TestSecretFilesRefusesConflictMissingInvalidPathOversizedFileAndNeverLeaksValues(t *testing.T) {
	type S struct {
		DBURL      bites.Secret `env:"DATABASE_URL"`
		SessionKey bites.Key    `env:"SESSION_KEY"`
	}
	secretFS := fstest.MapFS{
		"good":    {Data: []byte("hunter2\n")},
		"bad_key": {Data: []byte("hunter2-not-a-key\n")},
		"huge":    {Data: bytes.Repeat([]byte("a"), 64<<10+1)},
	}

	// Both NAME and NAME_FILE set simultaneously.
	e := loadErr[S](t, config.Sources{
		Env: []string{
			"DATABASE_URL=postgres://inline",
			"DATABASE_URL_FILE=good",
			"SESSION_KEY=" + strings.Repeat("0123456789abcdef", 4),
		},
		SecretFiles: secretFS,
	})
	has(t, e.Error(), "DATABASE_URL: DATABASE_URL and DATABASE_URL_FILE are both set; set one (env DATABASE_URL_FILE)")

	// Missing secret file, bad key value from file, oversized file, invalid traversal path.
	e = loadErr[S](t, config.Sources{
		Env: []string{
			"DATABASE_URL_FILE=/run/secrets/missing",
			"SESSION_KEY_FILE=bad_key",
		},
		SecretFiles: secretFS,
	})
	has(t, e.Error(), "DATABASE_URL: the secret file does not exist (env DATABASE_URL_FILE)")
	has(t, e.Error(), "SESSION_KEY: the key is not 64 hexadecimal characters or base64")
	has(t, e.Error(), "(env SESSION_KEY_FILE)")
	if strings.Contains(e.Error(), "/run/secrets/missing") || strings.Contains(e.Error(), "hunter2") {
		t.Fatalf("secret path or value leaked:\n%s", e)
	}

	// Oversized file.
	e = loadErr[S](t, config.Sources{
		Env: []string{
			"DATABASE_URL_FILE=huge",
			"SESSION_KEY=" + strings.Repeat("0123456789abcdef", 4),
		},
		SecretFiles: secretFS,
	})
	has(t, e.Error(), "DATABASE_URL: the secret file is over 65536 bytes, which a secret is not (env DATABASE_URL_FILE)")

	// Traversal and invalid paths.
	for _, badPath := range []string{"../etc/passwd", "/../etc/passwd", "", "/", ".", "//etc/passwd", "a//b"} {
		e = loadErr[S](t, config.Sources{
			Env: []string{
				"DATABASE_URL_FILE=" + badPath,
				"SESSION_KEY=" + strings.Repeat("0123456789abcdef", 4),
			},
			SecretFiles: secretFS,
		})
		has(t, e.Error(), `DATABASE_URL: the path is not valid for Sources.SecretFiles (no "..", no empty element) (env DATABASE_URL_FILE)`)
		if badPath != "" && strings.Contains(e.Error(), badPath) && badPath != "." && badPath != "/" {
			t.Fatalf("path %q leaked:\n%s", badPath, e)
		}
	}

	// Missing message and usage mention _FILE when SecretFiles is set.
	e = loadErr[S](t, config.Sources{SecretFiles: secretFS})
	has(t, e.Error(), "DATABASE_URL: missing; set DATABASE_URL or DATABASE_URL_FILE")
	has(t, e.Error(), "SESSION_KEY: missing; set SESSION_KEY or SESSION_KEY_FILE")

	// Declared KEY_FILE field still wins as its own setting even when SecretFiles is set.
	c := mustLoad[fileNamedSettings](t, config.Sources{
		Env:         []string{"LOG=a", "LOG_FILE=/var/log/x", "KEY=k", "KEY_FILE=/run/key"},
		SecretFiles: secretFS,
	})
	if c.KeyFile != "/run/key" || c.Key.Reveal() != "k" {
		t.Fatalf("%+v", c)
	}
}

func BenchmarkLoadLargeJSON(b *testing.B) {
	type item struct {
		Name string
		Port int
	}
	type cfg struct {
		Labels map[string]string `env:"LABELS"`
		Items  []item            `env:"ITEMS"`
	}
	var sb strings.Builder
	sb.WriteString("{\n  \"labels\": {\n")
	for i := range 2000 {
		if i > 0 {
			sb.WriteString(",\n")
		}
		sb.WriteString(fmt.Sprintf("    \"k%d\": \"v%d\"", i, i))
	}
	sb.WriteString("\n  },\n  \"items\": [\n")
	for i := range 200 {
		if i > 0 {
			sb.WriteString(",\n")
		}
		sb.WriteString(fmt.Sprintf("    {\"name\": \"s%d\", \"port\": %d}", i, 8000+i))
	}
	sb.WriteString("\n  ]\n}\n")
	fsys := fstest.MapFS{"app.json": &fstest.MapFile{Data: []byte(sb.String())}}
	src := config.Sources{Files: []config.File{{FS: fsys, Name: "app.json"}}}
	b.ReportAllocs()
	for b.Loop() {
		got, err := config.Load[cfg](src)
		if err != nil {
			b.Fatal(err)
		}
		if len(got.Labels) != 2000 || len(got.Items) != 200 {
			b.Fatalf("unexpected counts: %d %d", len(got.Labels), len(got.Items))
		}
	}
}

func TestASyntaxErrorInAFileIsListedAndNoSettingIsReportedMissingBecauseOfIt(t *testing.T) {
	for name, text := range map[string]string{
		"a.yaml": "db_url: x\n\tdb_pool_max: 1\n",
		"a.json": `{"db_url": "x",`,
		".env":   "DB_URL=x\nDB_POOL_MAX\n",
	} {
		s := config.Sources{Env: []string{"TIMEOUT=abc"}, Files: []config.File{{FS: files(map[string]string{name: text}), Name: name}}}
		s.Args = []string{"-lisen", ":1"}
		msg := loadErr[Config](t, s).Error()
		if strings.Contains(msg, "missing") {
			t.Errorf("%s: a setting is reported missing though the file that may set it was not read:\n%s", name, msg)
		}
		// Every other problem is still listed.
		has(t, msg, name+": ")
		has(t, msg, "TIMEOUT: expected a duration")
		has(t, msg, "-lisen: unknown setting")
	}
}

func TestAFileThatParsesStillReportsItsMissingSettings(t *testing.T) {
	// A file that parses and has another mistake, and an optional file that does not exist.
	fsys := files(map[string]string{"a.yaml": "db_url: x\ndb_url: y\n"})
	s := config.Sources{Files: []config.File{{FS: fsys, Name: "a.yaml"}, {FS: fsys, Name: "b.yaml", Optional: true}}}
	msg := loadErr[Config](t, s).Error()
	has(t, msg, "duplicate key")
	has(t, msg, "DB_POOL_MAX: missing")
	has(t, msg, "PEERS: missing")
}

func TestABoolFlagFollowedByABoolWordIsAProblemThatSaysToWriteItWithAnEqualsSign(t *testing.T) {
	type S struct {
		RO   bool            `flag:"read-only"`
		Dry  bites.Opt[bool] `flag:"dry-run"`
		Name string          `flag:"name" default:"x"`
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-read-only", "false"}, "write -read-only=false"},
		{[]string{"--read-only", "true", "-name", "a"}, "write -read-only=true"},
		{[]string{"-read-only", "0"}, "write -read-only=0"},
		{[]string{"-read-only", "-dry-run", "1"}, "write -dry-run=1"},
	} {
		e := loadErr[S](t, config.Sources{Args: c.args})
		if len(e.Problems) != 1 {
			t.Fatalf("%q: %v", c.args, e)
		}
		has(t, e.Error(), c.want)
	}
	// A word that is not a bool is the program's own, and so is one after "=".
	for _, args := range [][]string{{"-read-only", "serve"}, {"-read-only=true", "false"}, {"-read-only", "--", "false"}} {
		if !mustLoad[S](t, config.Sources{Args: args}).RO {
			t.Errorf("%q: read-only is false", args)
		}
	}
}

func TestASecondYAMLDocumentIsAProblemWithItsLine(t *testing.T) {
	type S struct {
		Name string `env:"NAME"`
		Port int    `env:"PORT" default:"1"`
	}
	load := func(text string) (S, error) {
		return config.Load[S](config.Sources{Files: []config.File{{FS: files(map[string]string{"a.yaml": text}), Name: "a.yaml"}}})
	}
	for text, line := range map[string]int{
		"name: one\n---\nname: two\nport: bogus\n": 3,
		"name: one\n---\n\n- a\n":                  4,
		"---\n---\nname: two\n":                    3,
		"name: one\n---\n---\nname: two\n":         4,
	} {
		_, err := load(text)
		var e *config.Error
		if !errors.As(err, &e) {
			t.Errorf("%q: %v, want a *config.Error", text, err)
			continue
		}
		has(t, e.Error(), fmt.Sprintf("a.yaml: a file holds one document of settings, and this one starts another: put every setting in the first and remove the --- (file a.yaml, line %d)", line))
	}
	// A syntax error in a later document is the file's syntax error.
	if _, err := load("name: one\n---\n\t: [\n"); err == nil || !strings.Contains(err.Error(), "not valid YAML") {
		t.Errorf("a broken second document: %v", err)
	}
	// An empty document after the settings is not a second one.
	for _, text := range []string{"---\nname: one\n", "name: one\n---\n", "name: one\n---\n# nothing\n", "name: one\n...\n", "name: one\n---\nnull\n---\n"} {
		if s, err := load(text); err != nil || s.Name != "one" {
			t.Errorf("%q: %q, %v", text, s.Name, err)
		}
	}
}

type selfSlice []selfSlice

type selfMap map[string]selfMap

type selfNode struct{ Children []selfNode }

type viaMap struct{ By map[string][]viaBack }

type viaBack struct{ Back viaMap }

func TestASettingsTypeThatContainsItselfIsRefusedAtLoad(t *testing.T) {
	type S struct {
		Nodes []selfNode `env:"NODES"`
	}
	mustPanic(t, "field Nodes.Children has type config_test.selfNode, which contains itself", func() { config.Load[S](config.Sources{}) })
	type M struct {
		Nodes map[string]selfNode `env:"NODES"`
	}
	mustPanic(t, "which contains itself", func() { config.Load[M](config.Sources{}) })
	type L struct {
		L selfSlice `env:"L"`
	}
	mustPanic(t, "field L has type config_test.selfSlice, which contains itself", func() { config.Load[L](config.Sources{}) })
	type P struct {
		P selfMap `env:"P"`
	}
	mustPanic(t, "which contains itself", func() { config.Load[P](config.Sources{}) })
	type V struct {
		V []viaMap `env:"V"`
	}
	mustPanic(t, "which contains itself", func() { config.Load[V](config.Sources{}) })
	// The same type twice, side by side, does not contain itself.
	type Twice struct {
		A []Host          `env:"A"`
		B map[string]Host `env:"B"`
		C [][]Host        `env:"C"`
	}
	config.Load[Twice](config.Sources{})
}

func TestNoParseErrorOfAFileHoldsAValue(t *testing.T) {
	const secret = "hunter2secret"
	type S struct {
		Password bites.Secret `env:"DB_PASSWORD"`
	}
	for name, texts := range map[string][]string{
		"a.yaml": {
			"db_password: *%s", "db_password: [*%s]", "<<: *%s", "a: 1\n---\nb: *%s", "db_password: \"%s", "db_password: '%s",
			"db_password: !%s", "db_password: !!int %s", "db_password: &%s", "db_password: %%%s", "db_password: @%s",
			"db_password: `%s", "db_password: |%s", "db_password: >%s", "db_password: {%s", "db_password: !h!%s x",
			"db_password: \"\\q%s\"", "db_password: %s: x", "db_password: - %s", "%%TAG !x! %s\n---\n", "db_password: \x01%s",
		},
		"a.json": {
			`{"db_password": %s}`, `{"db_password": "%s`, `{"db_password": "\q%s"}`, `{"db_password": 1%s}`,
			`{"db_password": "%s" "x"}`, `{"db_password": "x"} %s`, `{"db_password": n%s}`,
		},
		".env": {`DB_PASSWORD="%s`, `DB_PASSWORD=${%s}`, `DB_PASSWORD='%s' x`},
	} {
		for _, format := range texts {
			text := fmt.Sprintf(format, secret)
			_, err := config.Load[S](config.Sources{Files: []config.File{{FS: files(map[string]string{name: text}), Name: name}}})
			if err == nil {
				t.Errorf("%s %q: no error", name, text)
			} else if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%s %q: the error holds the value:\n%v", name, text, err)
			}
		}
	}
}

func TestAnAliasWithNoAnchorSaysToQuoteTheValueAndNamesItsLine(t *testing.T) {
	type S struct {
		Password bites.Secret `env:"DB_PASSWORD"`
	}
	e := loadErr[S](t, config.Sources{Files: []config.File{{FS: files(map[string]string{"a.yaml": "a: 1\ndb_password: *hunter2secret\n"}), Name: "a.yaml"}}})
	has(t, e.Error(), "a.yaml: not valid YAML: a value that starts with * is read as an alias, and no anchor has its name: quote the value (file a.yaml, line 2)")
}

func TestMin1sOnADurationIsTheDocumentedRefusal(t *testing.T) {
	type scalar struct {
		T time.Duration `env:"T" validate:"min=1s"`
	}
	type optional struct {
		T bites.Opt[time.Duration] `env:"T" validate:"oneof=1s 2s,max=1m"`
	}
	type elements struct {
		T []time.Duration `env:"T" validate:"dive,min=1s"`
	}
	type patterned struct {
		T time.Duration `env:"T" pattern:"^[0-9]+s$"`
	}
	const want = `field T is a time.Duration, whose bounds would be counted in nanoseconds; remove the validate tag and check it in Validate on `
	mustPanic(t, want, func() { config.Load[scalar](config.Sources{}) })
	mustPanic(t, want, func() { config.Load[optional](config.Sources{}) })
	mustPanic(t, want, func() { config.Load[elements](config.Sources{}) })
	mustPanic(t, want, func() { config.Load[patterned](config.Sources{}) })
}

func TestARuleThatCountsAListOfDurationsIsAccepted(t *testing.T) {
	type counted struct {
		T []time.Duration `env:"T" validate:"min=1"`
	}
	got, err := config.Load[counted](config.Sources{Env: []string{"T=1s,2s"}})
	if err != nil || len(got.T) != 2 {
		t.Fatalf("Load = %v, %v", got, err)
	}
}
