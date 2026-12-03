package bites_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

// The rows of the refusal table of ADR 0007 for the Input: its sections, their fields and types,
// forms, files and uploads, defaults and wire names. The harness (here, at, the runner and the
// shared fixtures) is refusal_test.go.

// The Inputs of the foreign tag rows (ADR 0021): tags another framework reads and bites does not.
type (
	tagValidate struct {
		Body struct {
			Name string `json:"name" validate:"required,min=3"`
		}
	}
	tagBindingDeep struct {
		Body struct {
			Lines []struct {
				Qty int `binding:"min=1"`
			}
		}
	}
	tagPath struct {
		Path struct {
			ID int64 `path:"id"`
		}
	}
	tagMinLength struct {
		Query struct {
			Q string `minLength:"3"`
		}
	}
	tagRequired struct {
		Body struct {
			Note bites.Opt[string] `required:"true"`
		}
	}
	tagJSONQuery struct {
		Query struct {
			PageSize int `json:"pageSize"`
		}
	}
)

// The types of the CSV and near-name rows (ADR 0042, ADR 0021): a CommaSeparated that is not the
// rule, and a method one edit from a rule's name with the rule's shape.
type (
	csvNoResult       []int64
	csvFalse          []int64
	csvScalar         int64
	typoDefaultsQuery struct{ Limit int }
)

func (csvNoResult) CommaSeparated()    {}
func (csvFalse) CommaSeparated() bool  { return false }
func (csvScalar) CommaSeparated() bool { return true }

func (typoDefaultsQuery) Default() map[string]string { return map[string]string{"Limit": "20"} }
func (InputDefaults) Defaults() map[string]string    { return map[string]string{"Limit": "20"} }
func (InputWireNames) WireNames() map[string]string  { return map[string]string{"PerPage": "per-page"} }

// The Inputs of the Defaults rows (ADR 0041).
type (
	defTypoQuery struct{ Limit dfltPage }
	DefTypoIn    struct{ Query defTypoQuery }

	defOptQuery struct{ Limit bites.Opt[int] }
	DefOptIn    struct{ Query defOptQuery }

	defListQuery struct{ Tags []string }
	DefListIn    struct{ Query defListQuery }

	defCSVQuery struct{ Stages commaList[int] }
	DefCSVIn    struct{ Query defCSVQuery }

	defPathParams struct{ ID int }
	DefPathIn     struct{ Path defPathParams }

	defRangeQuery struct{ Limit dfltPage }
	DefRangeIn    struct{ Query defRangeQuery }

	defEnumQuery struct{ Sort dfltOrder }
	DefEnumIn    struct{ Query defEnumQuery }

	defIntQuery struct{ N int }
	DefIntIn    struct{ Query defIntQuery }

	defBodyType struct{ Name string }
	DefBodyIn   struct{ Body defBodyType }

	defInnerBody struct{ Name string }
	defOuterBody struct{ Inner defInnerBody }
	DefNestedIn  struct{ Body defOuterBody }

	defEmbQuery struct{ dfltPaging }
	DefEmbIn    struct{ Query defEmbQuery }
)

func (defTypoQuery) Defaults() map[string]string  { return map[string]string{"Lmit": "5"} }
func (defOptQuery) Defaults() map[string]string   { return map[string]string{"Limit": "5"} }
func (defListQuery) Defaults() map[string]string  { return map[string]string{"Tags": "a"} }
func (defCSVQuery) Defaults() map[string]string   { return map[string]string{"Stages": "1,2"} }
func (defPathParams) Defaults() map[string]string { return map[string]string{"ID": "1"} }
func (defRangeQuery) Defaults() map[string]string { return map[string]string{"Limit": "500"} }
func (defEnumQuery) Defaults() map[string]string  { return map[string]string{"Sort": "up"} }
func (defIntQuery) Defaults() map[string]string   { return map[string]string{"N": "ten"} }
func (defBodyType) Defaults() map[string]string   { return map[string]string{"Name": "x"} }
func (defInnerBody) Defaults() map[string]string  { return map[string]string{"Name": "x"} }
func (defEmbQuery) Defaults() map[string]string   { return map[string]string{"Offst": "0"} }

// The Inputs of the Upload rows.
type (
	BodyReaderIn     struct{ Body bites.BodyReader }
	BodyReaderInJSON struct {
		Body struct{ File bites.BodyReader }
	}
	UploadInList  struct{ Body []bites.Upload }
	UploadInQuery struct{ Query struct{ File bites.Upload } }
)

type (
	PathNoField struct{ Path struct{ Name string } }
	ExtraPath   struct {
		Path struct {
			ID  int64
			Org string
		}
	}
	BadSection struct{ Query string }
	PtrSection struct{ Query *struct{ Page int } }
	PtrQuery   struct{ Query struct{ Page *int } }
	NullQuery  struct {
		Query struct{ Page bites.Null[int] }
	}
	OptNullQuery struct {
		Query struct{ Page bites.Opt[bites.Null[int]] }
	}
	MapQuery struct {
		Query struct{ Filter map[int]string }
	}
	StructQuery struct {
		Query struct{ Range struct{ From, To int } }
	}
	OptPath struct {
		Path struct{ ID bites.Opt[int64] }
	}
	ListPath  struct{ Path struct{ ID []int64 } }
	CSVPath   struct{ Path struct{ ID commaList[int64] } }
	CSVCookie struct {
		Cookie struct{ Ids commaList[int64] }
	}
	CSVForm struct {
		Form struct{ Ids commaList[int64] }
	}
	CSVBody struct {
		Body struct{ Ids commaList[int64] }
	}
	CSVOfOpt struct {
		Query struct{ Ids commaList[bites.Opt[int64]] }
	}
	CSVOfCSV struct {
		Query struct{ Ids commaList[commaList[int64]] }
	}
	CSVSigIn      struct{ Query struct{ Ids csvNoResult } }
	CSVFalseIn    struct{ Query struct{ Ids csvFalse } }
	CSVScalar     struct{ Query struct{ ID csvScalar } }
	TypoDefaults  struct{ Query typoDefaultsQuery }
	InputDefaults struct {
		Query struct{ Limit int }
	}
	InputWireNames struct {
		Query struct{ PerPage int }
	}
	DupQuery struct {
		Query struct{ PageSize, Page_Size int }
	}
	HiddenQuery  struct{ Query struct{ page int } }
	MixedEmbedIn struct {
		mixedSections
	}
	TwiceEmbedIn struct {
		idPathSection
		Path struct{ ID int }
	}
	HiddenBody struct {
		Body struct {
			Name   string
			secret int
		}
	}
	HiddenNested  struct{ Body struct{ Lines []hiddenLine } }
	EmbedPtrQuery struct{ Query struct{ *Paging } }
	Paging        struct{ Page int }
	DupEmbed      struct {
		Query struct {
			Paging
			Page int
		}
	}
	ListOfOpt struct {
		Query struct{ Tags []bites.Opt[string] }
	}
	BodyPtr    struct{ Body struct{ Note *string } }
	BodyString struct{ Body string }
	BodyOpt    struct {
		Body bites.Opt[string]
	}
	BodyOptRaw struct {
		Body bites.Opt[bites.Raw[struct{ N int }]]
	}
	BodyAny    struct{ Body struct{ Extra any } }
	BodyStamp  struct{ Body struct{ At stamp } }
	BodyStamps struct{ Body struct{ Ats []stamp } }
	StaleNames struct{ Query struct{ Page int } }
	ManyLists  struct {
		Query struct{ A, B, C, D, E, F, G, H, I []string }
	}

	FormOfInt  struct{ Form int }
	FormOfOpt  struct{ Form bites.Opt[int] }
	FormNested struct {
		Form struct{ Inner struct{ A string } }
	}
	FormNull struct {
		Form struct{ N bites.Null[string] }
	}
	FormPtr struct {
		Form *struct{ N string }
	}
)

type (
	WrongValidate  struct{ Query struct{ Page int } }
	PtrValidate    struct{ Query struct{ Page int } }
	BodyValidate   struct{ Body bodyWithValidate }
	RawJSONAnyBody struct {
		Body struct{ Style bites.RawJSON[any] }
	}
	RawJSONPtrBody struct {
		Body struct{ Style bites.RawJSON[*int] }
	}
	RawJSONFreeBody struct {
		Body struct {
			Style bites.RawJSON[json.RawMessage]
		}
	}
)

func (WrongValidate) Validate() string { return "" }
func (*PtrValidate) Validate() error   { return nil }

type bodyWithValidate struct{ Name string }

func (bodyWithValidate) Validate() error { return nil }

type withNames struct{ Page int }

func (withNames) WireNames() map[string]string { return map[string]string{"Page": "p", "Gone": "x"} }

type StaleNamesIn struct{ Query withNames }

type staleEmbeddedNames struct{ Page int }

func (staleEmbeddedNames) WireNames() map[string]string { return map[string]string{"Gone": "x"} }

type StaleEmbeddedNamesIn struct {
	Query struct {
		staleEmbeddedNames
		withoutNames
	}
}

type withoutNames struct{ Q string }

func TestEveryMistakeInAnInputIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"a wildcard with no Path section", func(a *bites.App) { here(); a.Get("/users/{id}", ok[Empty]) },
			"GET /users/{id}: the pattern has {id}, but Empty has no Path section", false},
		{"a wildcard with no field for it", func(a *bites.App) { here(); a.Get("/users/{id}", ok[PathNoField]) },
			"GET /users/{id}: the pattern has {id}, but PathNoField.Path has no field for it", false},
		{"a Path field with no wildcard", func(a *bites.App) { here(); a.Get("/users/{id}", ok[ExtraPath]) },
			"GET /users/{id}: ExtraPath.Path.Org has no {org} in the pattern", false},
		{"a wildcard of the group's prefix with no field", func(a *bites.App) { here(); a.Group("/orgs").Get("/{id}/{org}", ok[GetUser]) },
			"GET /orgs/{id}/{org}: the pattern has {org}, but GetUser.Path has no field for it", false},
		{"a Body on GET", func(a *bites.App) { here(); a.Get("/x", ok[BodyOnGet]) },
			"GET /x: BodyOnGet.Body is a Body section, but a GET route has no request body", false},
		{"a Body on DELETE", func(a *bites.App) { here(); a.Delete("/x", ok[BodyOnGet]) },
			"DELETE /x: BodyOnGet.Body is a Body section, but a DELETE route has no request body", false},
		{"a Body on HEAD", func(a *bites.App) { here(); a.Head("/x", ok[BodyOnGet]) },
			"HEAD /x: BodyOnGet.Body is a Body section, but a HEAD route has no request body", false},
		{"a field that is not a section", func(a *bites.App) { here(); a.Get("/x", ok[WithAuth]) },
			"GET /x: WithAuth.Auth is not a section (Path, Query, Header, Cookie, Form or Body), and no Provider of string covers this route", false},
		{"an Input that is not a struct", func(a *bites.App) { here(); a.Get("/x", ok[int]) },
			"GET /x: the handler's input must be a struct whose fields are the sections Path, Query, Header, Cookie, Form and Body, not int", false},
		{"an Input that is a pointer", func(a *bites.App) { here(); a.Get("/x", ok[*GetUser]) },
			"GET /x: the handler takes *bites_test.GetUser, a pointer; an Input is taken by value, because a pointer cannot say whether nil meant absent or null (use Opt[T] or Null[T] for a field)", false},
		{"a validate tag on a Body field, with no Validate to read it", func(a *bites.App) { here(); a.Post("/x", ok[tagValidate]) },
			"POST /x: tagValidate.Body.Name has a validate tag, which bites does not read, so its rules would never run: give the field a type of your own with a rule method (Length, Range, Items, Pattern, Format, Check), or run your validator in tagValidate.Validate", false},
		{"a binding tag deep in a Body list", func(a *bites.App) { here(); a.Post("/x", ok[tagBindingDeep]) },
			"POST /x: tagBindingDeep.Body.Lines.Qty has a binding tag, which bites does not read, so its rules would never run: give the field a type of your own with a rule method (Length, Range, Items, Pattern, Format, Check), or run your validator in tagBindingDeep.Validate", false},
		{"a path tag on a Path field", func(a *bites.App) { here(); a.Get("/x/{id}", ok[tagPath]) },
			"GET /x/{id}: tagPath.Path.ID has a path tag, which bites does not read, so it would not say where the value comes from: the section the field sits in says that, and its wire name comes from the naming policy or a WireNames method", false},
		{"a minLength tag on a Query field", func(a *bites.App) { here(); a.Get("/x", ok[tagMinLength]) },
			"GET /x: tagMinLength.Query.Q has a minLength tag, which bites does not read, so the bound would never be checked: a length is a Length method on the field's type", false},
		{"a required tag on a Body field", func(a *bites.App) { here(); a.Post("/x", ok[tagRequired]) },
			"POST /x: tagRequired.Body.Note has a required tag, which bites does not read, so it would not change whether the field may be missing: a plain field is required and an Opt[T] may be absent", false},
		{"a json tag that renames a Query field", func(a *bites.App) { here(); a.Get("/x", ok[tagJSONQuery]) },
			`GET /x: tagJSONQuery.Query.PageSize has a json tag naming it "pageSize", but its wire name is "page_size": a json tag is read in a JSON Body only, so name it with a WireNames method`, false},
		{"a section that is not a struct", func(a *bites.App) { here(); a.Get("/x", ok[BadSection]) },
			"GET /x: BadSection.Query must be a struct, not string", false},
		{"a section that is a pointer", func(a *bites.App) { here(); a.Get("/x", ok[PtrSection]) },
			"GET /x: PtrSection.Query is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null", false},
		{"a pointer in Query", func(a *bites.App) { here(); a.Get("/x", ok[PtrQuery]) },
			"GET /x: PtrQuery.Query.Page: *int is a pointer; a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]", false},
		{"a Null in Query", func(a *bites.App) { here(); a.Get("/x", ok[NullQuery]) },
			"GET /x: NullQuery.Query.Page is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing", false},
		{"an Opt of Null in Query", func(a *bites.App) { here(); a.Get("/x", ok[OptNullQuery]) },
			"GET /x: OptNullQuery.Query.Page: an Opt of Null[int] is not allowed in a text section; text has no null", false},
		{"a map in Query whose key is not a string", func(a *bites.App) { here(); a.Get("/x", ok[MapQuery]) },
			"GET /x: MapQuery.Query.Filter: the key of a map in a Query is a string, because it is the text a client writes in the brackets, and int is not: use map[string]string", false},
		{"a map in Path", func(a *bites.App) { here(); a.Get("/x/{id}", ok[MapPath]) },
			"GET /x/{id}: MapPath.Path.ID is a map, which only a Query section reads, as ?id[key]=value; a Path holds one value for each name, so give each key its own field", false},
		{"a map in Header", func(a *bites.App) { here(); a.Get("/x", ok[MapHeader]) },
			"GET /x: MapHeader.Header.XFilter is a map, which only a Query section reads, as ?x_filter[key]=value; a Header holds one value for each name, so give each key its own field", false},
		{"a map in Cookie", func(a *bites.App) { here(); a.Get("/x", ok[MapCookie]) },
			"GET /x: MapCookie.Cookie.Filter is a map, which only a Query section reads, as ?filter[key]=value; a Cookie holds one value for each name, so give each key its own field", false},
		{"a map in a Form", func(a *bites.App) { here(); a.Post("/x", ok[MapForm]) },
			"POST /x: MapForm.Form.Filter is a map, which only a Query section reads, as ?filter[key]=value; a Form holds one value for each name, so give each key its own field", false},
		{"a map of Opt in Query", func(a *bites.App) { here(); a.Get("/x", ok[MapOfOpt]) },
			"GET /x: MapOfOpt.Query.Filter: a map value cannot be Opt[int], absence means nothing there", false},
		{"a map of lists in Query", func(a *bites.App) { here(); a.Get("/x", ok[MapOfList]) },
			"GET /x: MapOfList.Query.Filter: a map in a Query holds one value for each key, and []string is a slice; a key sent twice is a 400, so there is no list under a key", false},
		{"a map of structs in Query", func(a *bites.App) { here(); a.Get("/x", ok[MapOfStruct]) },
			"GET /x: MapOfStruct.Query.Filter: struct { A int } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a map with a default", func(a *bites.App) { here(); a.Get("/x", ok[MapDefault]) },
			"GET /x: MapDefault.Query.Filter is a map and has a default: a default would be one map shared by every request or a copy made for each, so a map has none", false},
		{"an Items method on a map in Query", func(a *bites.App) { here(); a.Get("/x", ok[MapItems]) },
			"GET /x: MapItems.Query.Filter: bites_test.mapItems has an Items method, but Items bounds a list and bites_test.mapItems is a map: a map's size is its Members method, func() (min, max int)", false},
		{"more maps than a Query holds", func(a *bites.App) { here(); a.Get("/x", ok[MapTooMany]) },
			"GET /x: MapTooMany.Query: a Query can hold at most 4 maps", false},
		{"a struct in Query", func(a *bites.App) { here(); a.Get("/x", ok[StructQuery]) },
			"GET /x: StructQuery.Query.Range: struct { From int; To int } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"an Opt in Path", func(a *bites.App) { here(); a.Get("/x/{id}", ok[OptPath]) },
			"GET /x/{id}: OptPath.Path.ID is an Opt, but a path parameter is always present", false},
		{"an IfMatch in Query", func(a *bites.App) { here(); a.Put("/x", ok[EtagQueryIfMatch]) },
			"PUT /x: EtagQueryIfMatch.Query.IfMatch is an IfMatch, which is the If-Match header, so it belongs in the Header section and not in a Query section", false},
		{"an IfMatch under another name", func(a *bites.App) { here(); a.Put("/x", ok[EtagRenamed]) },
			`PUT /x: EtagRenamed.Header.Match is an IfMatch but its wire name is "Match": an IfMatch reads the If-Match header, so name the field IfMatch and give it no other wire name`, false},
		{"an Opt of IfMatch", func(a *bites.App) { here(); a.Put("/x", ok[EtagOptIfMatch]) },
			"PUT /x: EtagOptIfMatch.Header.IfMatch is an Opt of IfMatch, but an IfMatch is already absent when the request sent no If-Match: make the field an IfMatch and ask Present() in the handler", false},
		{"a list of IfMatch", func(a *bites.App) { here(); a.Put("/x", ok[EtagListIfMatch]) },
			"PUT /x: EtagListIfMatch.Header.IfMatch is a list of IfMatch, but If-Match is one header whose value is already a list of entity-tags: make the field an IfMatch", false},
		{"a list in Path", func(a *bites.App) { here(); a.Get("/x/{id}", ok[ListPath]) },
			"GET /x/{id}: ListPath.Path.ID is a list, but a path parameter holds one value", false},
		{"a CSV in Path", func(a *bites.App) { here(); a.Get("/x/{id}", ok[CSVPath]) },
			"GET /x/{id}: CSVPath.Path.ID is a comma-separated list, which only a Query or a Header section reads; a Path holds one value, and a repeated field is a plain []int64", false},
		{"a CSV in Cookie", func(a *bites.App) { here(); a.Get("/x", ok[CSVCookie]) },
			"GET /x: CSVCookie.Cookie.Ids is a comma-separated list, which only a Query or a Header section reads; a Cookie holds one value, and a repeated field is a plain []int64", false},
		{"a CSV in a Form", func(a *bites.App) { here(); a.Post("/x", ok[CSVForm]) },
			"POST /x: CSVForm.Form.Ids is a comma-separated list, which only a Query or a Header section reads; a Form holds one value, and a repeated field is a plain []int64", false},
		{"a CSV in a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[CSVBody]) },
			"POST /x: CSVBody.Body.Ids: bites_test.commaList[int64] is a comma-separated list, which only a Query or a Header section reads; in JSON a list is an array, so use []int64", false},
		{"a CSV of Opt", func(a *bites.App) { here(); a.Get("/x", ok[CSVOfOpt]) },
			"GET /x: CSVOfOpt.Query.Ids: a list element cannot be Opt[int64], absence means nothing there", false},
		{"a CSV of CSV", func(a *bites.App) { here(); a.Get("/x", ok[CSVOfCSV]) },
			"GET /x: CSVOfCSV.Query.Ids: bites_test.commaList[int64] is a slice; a slice is filled from repeated keys by the section, so its element type is what decodes from text", false},
		{"a CommaSeparated method that is not func() bool", func(a *bites.App) { here(); a.Get("/x", ok[CSVSigIn]) },
			"GET /x: CSVSigIn.Query.Ids: bites_test.csvNoResult has a CommaSeparated method, so it says it is read as one comma-separated value, but CommaSeparated must be func() bool: rename the method if it means something else", false},
		{"a CommaSeparated method that returns false", func(a *bites.App) { here(); a.Get("/x", ok[CSVFalseIn]) },
			"GET /x: CSVFalseIn.Query.Ids: bites_test.csvFalse.CommaSeparated returns false, which states nothing: drop the method, since a list is read from repeated keys unless CommaSeparated returns true", false},
		{"a CommaSeparated method on a type that is not a slice", func(a *bites.App) { here(); a.Get("/x", ok[CSVScalar]) },
			"GET /x: CSVScalar.Query.ID: bites_test.csvScalar has a CommaSeparated method, but CommaSeparated says a list is sent as one value: it is read on a named slice type, and bites_test.csvScalar is a int64", false},
		{"a method one edit from Defaults on a section", func(a *bites.App) { here(); a.Get("/x", ok[TypoDefaults]) },
			"GET /x: TypoDefaults.Query: typoDefaultsQuery has a method Default, one edit from the rule Defaults, which Registration reads and would not find; did you mean Defaults? Rename it Defaults if it states the rule, or give it a name that is not one edit from a rule's if it means something else", false},
		{"a Defaults method on the Input", func(a *bites.App) { here(); a.Get("/x", ok[InputDefaults]) },
			"GET /x: InputDefaults has a Defaults method, but Defaults is read on a section's own type, and the Input is not one: declare the section as a named type (type listQuery struct{ ... }, then Query listQuery) and give that type the method, since an inline Query struct{ ... } cannot carry a method", false},
		{"a WireNames method on the Input", func(a *bites.App) { here(); a.Get("/x", ok[InputWireNames]) },
			"GET /x: InputWireNames has a WireNames method, but WireNames is read on a section's own type, and the Input is not one: declare the section as a named type (type listQuery struct{ ... }, then Query listQuery) and give that type the method, since an inline Query struct{ ... } cannot carry a method", false},
		{"two fields with one wire name", func(a *bites.App) { here(); a.Get("/x", ok[DupQuery]) },
			`GET /x: DupQuery.Query.PageSize and DupQuery.Query.Page_Size both have the wire name "page_size"`, false},
		{"an unexported field in Query", func(a *bites.App) { here(); a.Get("/x", ok[HiddenQuery]) },
			"GET /x: HiddenQuery.Query.page is unexported, so nothing can fill it", false},
		{"an unexported field in a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[HiddenBody]) },
			"POST /x: HiddenBody.Body.secret: it is unexported, so nothing can fill it: give it an exported name, or tag it json:\"-\" to leave it out on purpose", false},
		{"an unexported field in a struct nested in a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[HiddenNested]) },
			"POST /x: hiddenLine.note: it is unexported, so nothing can fill it: give it an exported name, or tag it json:\"-\" to leave it out on purpose", false},
		{"an embedded struct of sections that also holds another field", func(a *bites.App) { here(); a.Get("/x/{id}", ok[MixedEmbedIn]) },
			"GET /x/{id}: MixedEmbedIn embeds mixedSections, which holds sections and also Me, which is not one: an embedded struct of an Input holds only sections (Path, Query, Header, Cookie, Form, Body); give Me to MixedEmbedIn itself", false},
		{"a section an embedded struct and the Input both give", func(a *bites.App) { here(); a.Get("/x/{id}", ok[TwiceEmbedIn]) },
			"GET /x/{id}: TwiceEmbedIn gets a Path section from both idPathSection and TwiceEmbedIn, and Go would read one and hide the other: keep one", false},
		{"an embedded pointer in Query", func(a *bites.App) { here(); a.Get("/x", ok[EmbedPtrQuery]) },
			"GET /x: EmbedPtrQuery.Query.Paging is an embedded pointer, which cannot be inlined; embed the struct by value", false},
		{"an embedded struct that repeats a wire name", func(a *bites.App) { here(); a.Get("/x", ok[DupEmbed]) },
			`GET /x: DupEmbed.Query.Paging.Page and DupEmbed.Query.Page both have the wire name "page"`, false},
		{"a WireNames entry that names no field", func(a *bites.App) { here(); a.Get("/x", ok[StaleNamesIn]) },
			"GET /x: StaleNamesIn.Query.WireNames names Gone, which is not a field", false},
		{"an embedded struct's WireNames entry that names no field of its own", func(a *bites.App) { here(); a.Get("/x", ok[StaleEmbeddedNamesIn]) },
			"GET /x: StaleEmbeddedNamesIn.Query.staleEmbeddedNames.WireNames names Gone, which is not a field", false},
		{"a list of Opt", func(a *bites.App) { here(); a.Get("/x", ok[ListOfOpt]) },
			"GET /x: ListOfOpt.Query.Tags: a list element cannot be Opt[string], absence means nothing there", false},
		{"more lists than a section holds", func(a *bites.App) { here(); a.Get("/x", ok[ManyLists]) },
			"GET /x: ManyLists.Query: a section can hold at most 8 lists", false},
		{"a Validate that does not return an error", func(a *bites.App) { here(); a.Get("/x", ok[WrongValidate]) },
			"GET /x: WrongValidate has a Validate method of type func() string; it must be func() error, so that it runs after decoding and reports its errors with Invalid", false},
		{"a Validate with a pointer receiver", func(a *bites.App) { here(); a.Get("/x", ok[PtrValidate]) },
			"GET /x: PtrValidate.Validate has a pointer receiver, but an Input is taken by value, so the method would never be found: declare it on PtrValidate", false},
		{"a Validate on a section instead of the Input", func(a *bites.App) { here(); a.Post("/x", ok[BodyValidate]) },
			"POST /x: BodyValidate.Body has a Validate method, but only the Input's Validate runs: move the checks to BodyValidate.Validate", false},
		{"a RawJSON of an interface", func(a *bites.App) { here(); a.Post("/x", ok[RawJSONAnyBody]) },
			"POST /x: RawJSONAnyBody.Body.Style: bites.RawJSON[interface {}] names no shape: an interface has none, so use json.RawMessage for any JSON", false},
		{"a RawJSON of a pointer", func(a *bites.App) { here(); a.Post("/x", ok[RawJSONPtrBody]) },
			"POST /x: RawJSONPtrBody.Body.Style: bites.RawJSON[*int]: null is already accepted, so name the type itself, RawJSON[int]", false},
		{"a RawJSON of free-form JSON", func(a *bites.App) { here(); a.Post("/x", ok[RawJSONFreeBody]) },
			"POST /x: RawJSONFreeBody.Body.Style: bites.RawJSON[encoding/json/jsontext.Value]: T is itself free-form JSON; use json.RawMessage, or name the shape the value has", false},
		{"a multipleOf tag", func(a *bites.App) { here(); a.Post("/x", ok[TagMultipleOf]) },
			"POST /x: TagMultipleOf.Body.N has a multipleOf tag, which bites does not read, so the step would never be checked: a step is a MultipleOf method on the field's type", false},
		{"a uniqueItems tag", func(a *bites.App) { here(); a.Post("/x", ok[TagUniqueItems]) },
			"POST /x: TagUniqueItems.Body.L has a uniqueItems tag, which bites does not read, so the items would never be compared: a list that holds no item twice is a Unique method on the field's type", false},
		{"a minProperties tag", func(a *bites.App) { here(); a.Post("/x", ok[TagMinProperties]) },
			"POST /x: TagMinProperties.Body.M has a minProperties tag, which bites does not read, so the bound would never be checked: a map's bound is a Members method on the field's type", false},
		{"a pointer in Body", func(a *bites.App) { here(); a.Post("/x", ok[BodyPtr]) },
			"POST /x: BodyPtr.Body.Note: a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]", false},
		{"a Body field that decodes itself and has no registered schema", func(a *bites.App) { here(); a.Post("/x", ok[BodyStamp]) },
			`POST /x: BodyStamp.Body.At: bites_test.stamp decodes itself through its own UnmarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with WithJSONSchema[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"a Body list whose elements decode themselves and have no registered schema", func(a *bites.App) { here(); a.Post("/x", ok[BodyStamps]) },
			`POST /x: BodyStamps.Body.Ats[]: bites_test.stamp decodes itself through its own UnmarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with WithJSONSchema[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an interface in Body", func(a *bites.App) { here(); a.Post("/x", ok[BodyAny]) },
			"POST /x: BodyAny.Body.Extra: a field of interface type cannot be decoded", false},
		{"a Body that is a string", func(a *bites.App) { here(); a.Post("/x", ok[BodyString]) },
			"POST /x: BodyString.Body is string; a Body is a struct, slice or map (read as JSON), []byte, Raw[T], Upload or BodyReader, and a form is a Form section beside it", false},
		{"a Form of an int", func(a *bites.App) { here(); a.Post("/x", ok[FormOfInt]) },
			"POST /x: FormOfInt.Form is int; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", false},
		{"a Form of an Opt", func(a *bites.App) { here(); a.Post("/x", ok[FormOfOpt]) },
			"POST /x: FormOfOpt.Form is Opt[int]; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", false},
		{"a Form with a struct field", func(a *bites.App) { here(); a.Post("/x", ok[FormNested]) },
			"POST /x: FormNested.Form.Inner: struct { A string } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a Form with a Null field", func(a *bites.App) { here(); a.Post("/x", ok[FormNull]) },
			"POST /x: FormNull.Form.N is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing", false},
		{"a Form on a GET", func(a *bites.App) { here(); a.Get("/x", ok[FormOfInt]) },
			"GET /x: FormOfInt.Form is a Form section, but a GET route has no request body", false},
		{"a pointer to a Form", func(a *bites.App) { here(); a.Post("/x", ok[FormPtr]) },
			"POST /x: FormPtr.Form is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null", false},
		{"a Body that is an Opt of a scalar", func(a *bites.App) { here(); a.Post("/x", ok[BodyOpt]) },
			"POST /x: BodyOpt.Body is Opt[string]; an Opt Body is a JSON body that may be absent, so it holds a struct, slice or map", false},
		{"a Body that is an Opt of a Raw", func(a *bites.App) { here(); a.Post("/x", ok[BodyOptRaw]) },
			"POST /x: BodyOptRaw.Body is Opt[Raw[struct { N int }]]; an Opt Body is a JSON body that may be absent, and a Raw[struct { N int }] is a Body of its own: give it without Opt", false},
		{"an Upload route with no MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[UploadIn]) },
			"POST /x: UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it", false},
		{"an Upload route with timeout and in-flight limits but no MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[UploadIn], bites.BodyTimeout(time.Minute)) },
			"POST /x: UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it", false},
		{"a BodyReader route with no MaxBody", func(a *bites.App) { here(); a.Put("/x", ok[BodyReaderIn]) },
			"PUT /x: BodyReaderIn.Body is a BodyReader, but the route has no MaxBody: how much a route may receive is the application's decision (a part wants 8 MiB, a video 2 GiB), so there is no default; give MaxBody(n) to the route or to a group above it", false},
		{"a BodyReader on a GET route", func(a *bites.App) { here(); a.Get("/x", ok[BodyReaderIn], bites.MaxBody(1<<20)) },
			"GET /x: BodyReaderIn.Body is a Body section, but a GET route has no request body", false},
		{"a BodyReader as a field of a JSON body", func(a *bites.App) { here(); a.Put("/x", ok[BodyReaderInJSON], bites.MaxBody(1<<20)) },
			"PUT /x: BodyReaderInJSON.Body holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body", false},
		{"an Upload on a GET route", func(a *bites.App) { here(); a.Get("/x", ok[UploadIn], bites.MaxBody(1<<20)) },
			"GET /x: UploadIn.Body is a Body section, but a GET route has no request body", false},
		{"an Upload as a field of a JSON body", func(a *bites.App) { here(); a.Post("/x", ok[UploadInJSON], bites.MaxBody(1<<20)) },
			"POST /x: UploadInJSON.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"a list of Uploads as the Body", func(a *bites.App) { here(); a.Post("/x", ok[UploadInList], bites.MaxBody(1<<20)) },
			"POST /x: UploadInList.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"an Upload in a text section", func(a *bites.App) { here(); a.Post("/x", ok[UploadInQuery], bites.MaxBody(1<<20)) },
			"POST /x: UploadInQuery.Query.File: bites.Upload is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a Form on a GET route whose file would make it multipart", func(a *bites.App) { here(); a.Get("/x", ok[FormWithFile], bites.MaxBody(1<<20)) },
			"GET /x: FormWithFile.Form is a Form section, but a GET route has no request body", false},
		{"a bare FormFile in a Form on a route with no MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[FormWithFile]) },
			"POST /x: FormWithFile.Form.Cover is a bare FormFile, which has no MaxSize, so the most the route may receive cannot be derived from FormWithFile.Form: make it a type that embeds FormFile with a method MaxSize() int64, or give the route or its group MaxBody", false},
		{"a file type with no MaxSize in a Form on a route with no MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[MPNoSizeNamed]) },
			"POST /x: MPNoSizeNamed.Form.Cover is a noSizeFile, which has no MaxSize, so the most the route may receive cannot be derived from MPNoSizeNamed.Form: give noSizeFile a method MaxSize() int64, or give the route or its group MaxBody", false},
		{"a list of files with no Items on a route with no MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[MPListNoItems]) },
			"POST /x: MPListNoItems.Form.Pics is a list of files with no Items method, so how many files it holds, and the most the route may receive, cannot be derived from MPListNoItems.Form: make it a named slice type with a method Items() (min, max int), or give the route or its group MaxBody", false},
		{"a list of files with a Unique method", func(a *bites.App) { here(); a.Post("/x", ok[MPListUnique]) },
			"POST /x: MPListUnique.Form.Pics: bites_test.uniquePics.Unique cannot be checked: its item type bites_test.sizedPic is a struct, and only a string, boolean, number, UUID or ULID has an equality a client can be told: state which part of the item must not repeat in the Input's Validate", false},
		{"a MaxBody smaller than what the Form's files and fields derive", func(a *bites.App) { here(); a.Post("/x", ok[MPSized], bites.MaxBody(1<<20)) },
			"POST /x: MPSized.Form: the route is given MaxBody(1048576), but a valid request to this form can be 1703936 bytes (the MaxSize of its files, 1048576 bytes of text by Limits.MaxFormBytes when it has a text field, and 1024 bytes of framing for each of 128 parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(1703936)", false},
		{"an Input with both a Body and a Form", func(a *bites.App) { here(); a.Post("/x", ok[BodyAndForm]) },
			"POST /x: BodyAndForm has both BodyAndForm.Body and BodyAndForm.Form, and a request has one body: keep Form for a form (urlencoded, or multipart when it holds a file), or Body for JSON, Raw[T], []byte, Upload or BodyReader", false},
		{"a FormFile in a Query", func(a *bites.App) { here(); a.Post("/x", ok[QueryFile]) },
			"POST /x: QueryFile.Query.Cover is a FormFile in a Query; a file is a part of a multipart body, so move the field to the Input's Form section", false},
		{"a FormFile in a Header", func(a *bites.App) { here(); a.Post("/x", ok[HeaderFile]) },
			"POST /x: HeaderFile.Header.Cover is a FormFile in a Header; a file is a part of a multipart body, so move the field to the Input's Form section", false},
		{"a FormFile in a JSON body", func(a *bites.App) { here(); a.Post("/x", ok[JSONFile]) },
			"POST /x: JSONFile.Body.Cover is a FormFile in a JSON body; a file is a part of a multipart body, so move the fields to a Form section of the Input, which is read as multipart/form-data when it holds a file", false},
		{"a pointer to a FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPPtrFile], bites.MaxBody(1<<20)) },
			"POST /x: MPPtrFile.Form.Cover is a *bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a map of FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPMapFile], bites.MaxBody(1<<20)) },
			"POST /x: MPMapFile.Form.Cover is a map[string]bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"an array of FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPArrayFile], bites.MaxBody(1<<20)) },
			"POST /x: MPArrayFile.Form.Cover is a [2]bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"an Opt of a slice of FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPOptList], bites.MaxBody(1<<20)) },
			"POST /x: MPOptList.Form.Cover is a bites.Opt[[]bites.FormFile]; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a slice of Opt of FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPListOpt], bites.MaxBody(1<<20)) },
			"POST /x: MPListOpt.Form.Cover is a []bites.Opt[bites.FormFile]; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a []byte as a file field", func(a *bites.App) { here(); a.Post("/x", ok[MPBytes], bites.MaxBody(1<<20)) },
			"POST /x: MPBytes.Form.Cover is a []uint8; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"a multipart.FileHeader as a file field", func(a *bites.App) { here(); a.Post("/x", ok[MPHeader], bites.MaxBody(1<<20)) },
			"POST /x: MPHeader.Form.Cover is a *multipart.FileHeader; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"an io.Reader as a file field", func(a *bites.App) { here(); a.Post("/x", ok[MPReader], bites.MaxBody(1<<20)) },
			"POST /x: MPReader.Form.Cover is a io.Reader; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"an Accept entry that is not a media type", func(a *bites.App) { here(); a.Post("/x", ok[MPAccept1], bites.MaxBody(1<<20)) },
			`POST /x: MPAccept1.Form.Cover: badAccept1.Accept returns "image"; an entry is a media type such as image/png or image/*`, false},
		{"an Accept entry whose content bites cannot tell", func(a *bites.App) { here(); a.Post("/x", ok[MPAccept4], bites.MaxBody(1<<20)) },
			`POST /x: MPAccept4.Form.Cover: badAccept4.Accept returns "text/csv"; the content of a file is checked, and bites can tell only image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream: list one of those (text/plain is any text, such as CSV, JSON or HTML, so check the rest in Validate)`, false},
		{"an Accept of a major type bites cannot tell", func(a *bites.App) { here(); a.Post("/x", ok[MPAccept5], bites.MaxBody(1<<20)) },
			`POST /x: MPAccept5.Form.Cover: badAccept5.Accept returns "font/*"; the content of a file is checked, and bites can tell only image/png, image/jpeg, image/gif, image/webp, image/bmp, image/x-icon, image/avif, image/heic, application/pdf, application/zip, application/gzip, audio/mpeg, audio/wav, application/ogg, video/mp4, video/webm, text/plain, application/octet-stream: list one of those (text/plain is any text, such as CSV, JSON or HTML, so check the rest in Validate)`, false},
		{"a Dimensions that is not func() bites.Dimensions", func(a *bites.App) { here(); a.Post("/x", ok[MPDimsSig], bites.MaxBody(1<<20)) },
			"POST /x: MPDimsSig.Form.Cover: badDimsSig.Dimensions is func() int; it must be func() bites.Dimensions, the pixels an image may have", false},
		{"a Dimensions with no maximum", func(a *bites.App) { here(); a.Post("/x", ok[MPDimsZero], bites.MaxBody(1<<20)) },
			"POST /x: MPDimsZero.Form.Cover: badDimsZero.Dimensions returns MaxWidth 0 and MaxHeight 0; both are the most pixels an image may have, and both are needed because a small file can declare a huge image (a decompression bomb)", false},
		{"a Dimensions with a minimum over its maximum", func(a *bites.App) { here(); a.Post("/x", ok[MPDimsMin], bites.MaxBody(1<<20)) },
			"POST /x: MPDimsMin.Form.Cover: badDimsMin.Dimensions returns MinWidth 101, MinHeight 0, MaxWidth 100 and MaxHeight 100; a minimum is zero or more and at most its maximum", false},
		{"a Dimensions with no Accept", func(a *bites.App) { here(); a.Post("/x", ok[MPDimsNone], bites.MaxBody(1<<20)) },
			"POST /x: MPDimsNone.Form.Cover: badDimsNone.Dimensions needs badDimsNone.Accept to list only image/png, image/jpeg and image/gif, the formats whose size the standard library reads (image/webp is not among them)", false},
		{"a Dimensions with an Accept the standard library cannot measure", func(a *bites.App) { here(); a.Post("/x", ok[MPDimsWebp], bites.MaxBody(1<<20)) },
			"POST /x: MPDimsWebp.Form.Cover: badDimsWebp.Dimensions needs badDimsWebp.Accept to list only image/png, image/jpeg and image/gif, the formats whose size the standard library reads (image/webp is not among them)", false},
		{"an Accept with no entry", func(a *bites.App) { here(); a.Post("/x", ok[MPAccept2], bites.MaxBody(1<<20)) },
			"POST /x: MPAccept2.Form.Cover: badAccept2.Accept returns an empty list; an entry is a media type such as image/png or image/*", false},
		{"an Accept of */*", func(a *bites.App) { here(); a.Post("/x", ok[MPAccept3], bites.MaxBody(1<<20)) },
			`POST /x: MPAccept3.Form.Cover: badAccept3.Accept returns "*/*"; an entry is a media type such as image/png or image/*`, false},
		{"a MaxSize of zero", func(a *bites.App) { here(); a.Post("/x", ok[MPSize0], bites.MaxBody(1<<20)) },
			"POST /x: MPSize0.Form.Cover: badSize0.MaxSize returns 0; it is the most bytes of the file, and at most MaxBody", false},
		{"a MaxSize over MaxBody", func(a *bites.App) { here(); a.Post("/x", ok[MPSizeBig], bites.MaxBody(1<<20)) },
			"POST /x: MPSizeBig.Form.Cover: badSizeBig.MaxSize returns 2097152; it is the most bytes of the file, and at most MaxBody", false},
		{"a MaxSize that is not func() int64", func(a *bites.App) { here(); a.Post("/x", ok[MPSizeType], bites.MaxBody(1<<20)) },
			"POST /x: MPSizeType.Form.Cover: badSizeType.MaxSize is func() int; it must be func() int64, the most bytes of the file", false},
		{"a file type with fields besides the FormFile", func(a *bites.App) { here(); a.Post("/x", ok[MPExtra], bites.MaxBody(1<<20)) },
			"POST /x: MPExtra.Form.Cover is a extraFile with fields besides the embedded FormFile; a file type is a FormFile or a struct whose only field is an embedded FormFile", false},
		{"a multipart Form with more than 8 lists", func(a *bites.App) { here(); a.Post("/x", ok[MPNineLists], bites.MaxBody(1<<20)) },
			"POST /x: MPNineLists.Form.I has more than 8 lists", false},
		{"a Form and an Upload in one Input", func(a *bites.App) { here(); a.Post("/x", ok[MPAndUpload], bites.MaxBody(1<<20)) },
			"POST /x: MPAndUpload holds a Form and an Upload; a request body is read one way", false},
		{"a Defaults entry that names no field", func(a *bites.App) { here(); a.Get("/x", ok[DefTypoIn]) },
			"GET /x: DefTypoIn.Query.Defaults names Lmit, which is not a field of defTypoQuery (its fields: Limit)", false},
		{"a Defaults entry that names no field of an embedded section", func(a *bites.App) { here(); a.Get("/x", ok[DefEmbIn]) },
			"GET /x: DefEmbIn.Query.Defaults names Offst, which is not a field of defEmbQuery (its fields: Limit, Offset)", false},
		{"a default for a path parameter", func(a *bites.App) { here(); a.Get("/x/{id}", ok[DefPathIn]) },
			"GET /x/{id}: DefPathIn.Path.ID has a default, but a path parameter is always present", false},
		{"a default for an Opt", func(a *bites.App) { here(); a.Get("/x", ok[DefOptIn]) },
			"GET /x: DefOptIn.Query.Limit is an Opt and has a default: a default removes the absence an Opt exists to report, so make it a plain int", false},
		{"a default for a list", func(a *bites.App) { here(); a.Get("/x", ok[DefListIn]) },
			"GET /x: DefListIn.Query.Tags is a list and has a default: a list default would be one slice shared by every request or a copy made for each, so a list has none", false},
		{"a default for a comma-separated list", func(a *bites.App) { here(); a.Get("/x", ok[DefCSVIn]) },
			"GET /x: DefCSVIn.Query.Stages is a list and has a default: a list default would be one slice shared by every request or a copy made for each, so a list has none", false},
		{"a default outside its type's Range", func(a *bites.App) { here(); a.Get("/x", ok[DefRangeIn]) },
			"GET /x: DefRangeIn.Query.Limit has the default \"500\", which its own type refuses: expected an integer between 1 and 100", false},
		{"a default that is not one of its enum's Values", func(a *bites.App) { here(); a.Get("/x", ok[DefEnumIn]) },
			"GET /x: DefEnumIn.Query.Sort has the default \"up\", which its own type refuses: expected one of: risk, due, name", false},
		{"a default that is not a value of its type", func(a *bites.App) { here(); a.Get("/x", ok[DefIntIn]) },
			"GET /x: DefIntIn.Query.N has the default \"ten\", which its own type refuses: expected an integer", false},
		{"a Defaults method on a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[DefBodyIn]) },
			"POST /x: DefBodyIn.Body: defBodyType has a Defaults method, but a JSON Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query", false},
		{"a Defaults method on a type nested in a JSON Body", func(a *bites.App) { here(); a.Post("/x", ok[DefNestedIn]) },
			"POST /x: DefNestedIn.Body: defInnerBody has a Defaults method, but a JSON Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query", false},
	})
}

type hiddenLine struct {
	Qty  int
	note string
}

type mixedSections struct {
	Path struct{ ID int }
	Me   string
}

type (
	TagMultipleOf struct {
		Body struct {
			N float64 `multipleOf:"0.5"`
		}
	}
	TagUniqueItems struct {
		Body struct {
			L []string `uniqueItems:"true"`
		}
	}
	TagMinProperties struct {
		Body struct {
			M map[string]string `minProperties:"1"`
		}
	}
)
