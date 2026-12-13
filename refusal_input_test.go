package bites_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nevindra/bites"
)

type CommaHeader struct {
	Ids []int `header:"X-Ids,comma"`
}

type DurQuery struct {
	Wait time.Duration `query:"wait"`
}

type DurBody struct {
	Body struct {
		Every time.Duration `json:"every"`
	}
}

// The rows of the refusal table of ADR 0007 for the Input: its sections, their fields and types,
// forms, files and uploads, defaults and wire names. The harness (here, at, the runner and the
// shared fixtures) is refusal_test.go.

// The Inputs of the request view rows.
type (
	ViewJSONTag struct {
		Request bites.Request `json:"r"`
	}
	ViewPtr  struct{ Request *bites.Request }
	ViewOpt  struct{ Request bites.Opt[bites.Request] }
	ViewBody struct{ Body bites.Request }
	ViewForm struct {
		Form struct{ R bites.Opt[bites.Request] }
	}
)

// The Inputs of the foreign tag rows (ADR 0021): tags another framework reads and bites does not.
type (
	tagBindingDeep struct {
		Body struct {
			Lines []struct {
				Qty int `binding:"min=1"`
			}
		}
	}
	tagPath struct {
		ID int64 `path:"id" path:"id"`
	}
	tagMinLength struct {
		Q string `query:"q" minLength:"3"`
	}
	tagRequired struct {
		Body struct {
			Note bites.Opt[string] `required:"true"`
		}
	}
	tagJSONQuery struct {
		PageSize int `query:"page_size" json:"pageSize"`
	}
)

// The type of the retired CommaSeparated row (ADR 0042): the method an earlier version read.
type (
	csvFalse []int64
)

func (csvFalse) CommaSeparated() bool { return true }

func (InputDefaults) Defaults() map[string]string   { return map[string]string{"Limit": "20"} }
func (InputWireNames) WireNames() map[string]string { return map[string]string{"PerPage": "per-page"} }

// The Inputs of the Defaults rows (ADR 0041).
type (
	defOptQuery struct {
		Limit bites.Opt[int] `query:"limit" default:"5"`
	}
	DefOptIn struct{ defOptQuery }

	defListQuery struct {
		Tags []string `query:"tags" default:"a"`
	}
	DefListIn struct{ defListQuery }

	defCSVQuery struct {
		Stages []int `query:"stages,comma" default:"1,2"`
	}
	DefCSVIn struct{ defCSVQuery }

	defPathParams struct {
		ID int `path:"id" default:"1"`
	}
	DefPathIn struct{ defPathParams }

	defRangeQuery struct {
		Limit dfltPage `query:"limit" validate:"min=1,max=100" default:"500"`
	}
	DefRangeIn struct{ defRangeQuery }

	defEnumQuery struct {
		Sort dfltOrder `query:"sort" validate:"oneof=risk due name" default:"up"`
	}
	DefEnumIn struct{ defEnumQuery }

	defIntQuery struct {
		N int `query:"n" default:"ten"`
	}
	DefIntIn struct{ defIntQuery }

	defBodyType struct{ Name string }
	DefBodyIn   struct{ Body defBodyType }

	defInnerBody struct{ Name string }
	defOuterBody struct{ Inner defInnerBody }
	DefNestedIn  struct{ Body defOuterBody }
)

func (defBodyType) Defaults() map[string]string  { return map[string]string{"Name": "x"} }
func (defInnerBody) Defaults() map[string]string { return map[string]string{"Name": "x"} }

// The Inputs of the Upload rows.
type (
	BodyReaderIn     struct{ Body bites.BodyReader }
	BodyReaderInJSON struct {
		Body struct{ File bites.BodyReader }
	}
	UploadInList  struct{ Body []bites.Upload }
	UploadInQuery struct {
		File bites.Upload `query:"file"`
	}
)

type (
	PathNoField struct {
		Name string `path:"name"`
	}
	ExtraPath struct {
		ID  int64  `path:"id"`
		Org string `path:"org"`
	}
	BadSection struct{ Query string }
	PtrSection struct{ Query *struct{ Page int } }
	PtrQuery   struct {
		Page *int `query:"page"`
	}
	NullQuery struct {
		Page bites.Null[int] `query:"page"`
	}
	OptNullQuery struct {
		Page bites.Opt[bites.Null[int]] `query:"page"`
	}
	MapQuery struct {
		Filter map[int]string `query:"filter"`
	}
	StructQuery struct {
		Range struct{ From, To int } `query:"range"`
	}
	OptPath struct {
		ID bites.Opt[int64] `path:"id"`
	}
	ListPath struct {
		ID []int64 `path:"id"`
	}
	CSVPath struct {
		ID []int64 `path:"id,comma"`
	}
	CSVCookie struct {
		Ids []int64 `cookie:"ids,comma"`
	}
	CSVForm struct {
		Form struct {
			Ids []int64 `form:"ids,comma"`
		}
	}
	CSVOfOpt struct {
		Ids []bites.Opt[int64] `query:"ids,comma"`
	}
	CSVOfCSV struct {
		Ids [][]int64 `query:"ids,comma"`
	}
	CSVFalseIn struct {
		Ids csvFalse `query:"ids"`
	}
	InputDefaults struct {
		Limit int `query:"limit"`
	}
	InputWireNames struct {
		PerPage int `query:"per_page"`
	}
	DupQuery struct {
		PageSize  int `query:"page_size"`
		Page_Size int `query:"page_size"`
	}
	HiddenQuery struct {
		page int `query:"page"`
	}
	MixedEmbedIn struct {
		mixedSections
	}
	TwiceEmbedIn struct {
		idPathSection
		ID int `path:"id"`
	}
	HiddenBody struct {
		Body struct {
			Name   string
			secret int
		}
	}
	HiddenNested  struct{ Body struct{ Lines []hiddenLine } }
	EmbedPtrQuery struct{ *Paging }
	Paging        struct {
		Page int `query:"page"`
	}
	DupEmbed struct {
		Paging
		Page int `query:"page"`
	}
	ListOfOpt struct {
		Tags []bites.Opt[string] `query:"tags"`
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
	ManyLists  struct {
		A []string `query:"a"`
		B []string `query:"b"`
		C []string `query:"c"`
		D []string `query:"d"`
		E []string `query:"e"`
		F []string `query:"f"`
		G []string `query:"g"`
		H []string `query:"h"`
		I []string `query:"i"`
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
	WrongValidate struct {
		Page int `query:"page"`
	}
	ValueValidate struct {
		Page int `query:"page"`
	}
	BodyValidate   struct{ Body bodyWithValidate }
	NestedValidate struct {
		Body struct{ Items []bodyWithValidate }
	}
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
func (ValueValidate) Validate() error  { return nil }

type bodyWithValidate struct{ Name string }

func (bodyWithValidate) Validate() error { return nil }

// The Inputs of the source tag rows (decision D1 of the readable API): a field says where it comes
// from with its own tag, and every key an Input field may carry is checked.
type (
	TagNearMiss struct {
		Q string `qeury:"q"`
	}
	TagUnknown struct {
		Q string `query:"q" frobnicate:"x"`
	}
	TagForeignURI struct {
		ID int64 `uri:"id"`
	}
	TagRuleNoSource struct {
		Limit int `validate:"min=1"`
	}
	TagTwoSources struct {
		Q string `query:"q" header:"Q"`
	}
	TagEmptyName struct {
		Q string `query:""`
	}
	TagBadOption struct {
		Q []string `query:"q,explode"`
	}
	TagBadHeaderName struct {
		Token string `header:"X Token"`
	}
	TagBadPathName struct {
		ID int64 `path:"{id}"`
	}
	TagBadQueryName struct {
		Q string `query:"a&b"`
	}
	TagOnBody struct {
		Body struct{ Name string } `query:"body"`
	}
	TagRuleOnForm struct {
		Form struct{ Name string } `validate:"min=1"`
	}
	TagQueryInBody struct {
		Body struct {
			Name string `query:"name"`
		}
	}
	TagQueryInForm struct {
		Form struct {
			Name string `query:"name"`
		}
	}
	TagOnEmbedded struct {
		Paging `query:"paging"`
	}
	RetiredHeader struct {
		Header struct{ XRequestID string }
	}
	RetiredPath struct {
		Path struct{ ID int64 }
	}
	UploadOther struct {
		File bites.Upload
	}
)

func TestEveryMistakeInAnInputIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"a tag key one edit from a source key", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagNearMiss]) },
			"GET /x: TagNearMiss.Q has a qeury tag, which bites does not read; did you mean query? An Input field takes path, query, header, cookie, validate, pattern, default or example", false},
		{"a tag key bites does not read on an Input field", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagUnknown]) },
			"GET /x: TagUnknown.Q has a frobnicate tag, which bites does not read: an Input field takes path, query, header, cookie, validate, pattern, default or example", false},
		{"a uri tag another framework reads", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[TagForeignURI]) },
			`GET /x/{id}: TagForeignURI.ID has a uri tag, which bites does not read: a path value is a field tagged path:"id"`, false},
		{"a rule tag on a field with no source", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagRuleNoSource]) },
			"GET /x: TagRuleNoSource.Limit has a validate tag but no source: give it a path, query, header or cookie tag, as `query:\"limit\" validate:\"min=1\"`", false},
		{"two source tags on one field", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagTwoSources]) },
			"GET /x: TagTwoSources.Q has both a query and a header tag, and a value comes from one place: keep one", false},
		{"a source tag with an empty name", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagEmptyName]) },
			`GET /x: TagEmptyName.Q has query:"", which names nothing: write the name a client sends, as query:"q"`, false},
		{"a source tag option bites does not read", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagBadOption]) },
			`GET /x: TagBadOption.Q has query:"q,explode", whose option "explode" bites does not read: the one option is ,comma, on a query list (query:"tags,comma")`, false},
		{"a header tag that is not a header name", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagBadHeaderName]) },
			`GET /x: TagBadHeaderName.Token has header:"X Token", which is not a header name: a header name is letters, digits and -, as X-Request-Id`, false},
		{"a path tag that is written with its braces", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[TagBadPathName]) },
			`GET /x/{id}: TagBadPathName.ID has path:"{id}", which is not a wildcard name: write the name inside the braces of the pattern, as path:"id" for {id}`, false},
		{"a query tag a client cannot send as one name", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagBadQueryName]) },
			`GET /x: TagBadQueryName.Q has query:"a&b", which a client cannot send as one name: a query name has no space, =, & or ;`, false},
		{"a source tag on the Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOnBody]) },
			"POST /x: TagOnBody.Body is the request body by its name, so its query tag says nothing: drop the tag, or rename the field if it is a query value", false},
		{"a rule tag on the Form itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagRuleOnForm]) },
			"POST /x: TagRuleOnForm.Form has a validate tag, but a Form is a struct of fields and has no rule of its own: write the rules on its fields", false},
		{"a query tag on a Body member", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagQueryInBody]) },
			`POST /x: TagQueryInBody.Body.Name has a query tag, but a Body member takes its name from json, not query: write json:"name", or move the field out of the Body onto the Input`, false},
		{"a query tag on a Form member", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagQueryInForm]) },
			`POST /x: TagQueryInForm.Form.Name has a query tag, but a Form member takes its name from form, not query: write form:"name", or move the field out of the Form onto the Input`, false},
		{"a source tag on an embedded struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOnEmbedded]) },
			"GET /x: TagOnEmbedded.Paging is an embedded struct whose fields join the Input, so its own tag `query:\"paging\"` is read by nothing: drop it, and tag the fields inside", false},
		{"a Header section of an earlier version", func(a *bites.App) { here(); a.Public().Get("/x", ok[RetiredHeader]) },
			"GET /x: RetiredHeader.Header is a Header section, which bites no longer reads: a field says where it comes from with its own tag, so write the fields on RetiredHeader itself (or on a struct it embeds, to share them): XRequestID string `header:\"X-Request-Id\"`; and read them as in.XRequestID, not in.Header.XRequestID", false},
		{"a Path section of an earlier version", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[RetiredPath]) },
			"GET /x/{id}: RetiredPath.Path is a Path section, which bites no longer reads: a field says where it comes from with its own tag, so write the fields on RetiredPath itself (or on a struct it embeds, to share them): ID int64 `path:\"id\"`; and read them as in.ID, not in.Path.ID", false},
		{"an Upload under a name that is not Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadOther]) },
			"POST /x: UploadOther.File has type Upload, which reads the request body, but only the field named Body is the body: rename it Body", false},
		{"a wildcard with no path field", func(a *bites.App) { here(); a.Public().Get("/users/{id}", ok[Empty]) },
			"GET /users/{id}: the pattern has {id}, but Empty has no field tagged path:\"id\": add one, as ID string `path:\"id\"`", false},
		{"a wildcard with no field for it", func(a *bites.App) { here(); a.Public().Get("/users/{id}", ok[PathNoField]) },
			"GET /users/{id}: the pattern has {id}, but PathNoField has no field tagged path:\"id\": add one, as ID string `path:\"id\"`", false},
		{"a path field with no wildcard", func(a *bites.App) { here(); a.Public().Get("/users/{id}", ok[ExtraPath]) },
			`GET /users/{id}: ExtraPath.Org is tagged path:"org", but the pattern has no {org}: add the wildcard to the pattern, or read the value from the query`, false},
		{"a wildcard of the group's prefix with no field", func(a *bites.App) { here(); a.Public().Group("/orgs").Get("/{id}/{org}", ok[GetUser]) },
			"GET /orgs/{id}/{org}: the pattern has {org}, but GetUser has no field tagged path:\"org\": add one, as Org string `path:\"org\"`", false},
		{"a Body on GET", func(a *bites.App) { here(); a.Public().Get("/x", ok[BodyOnGet]) },
			"GET /x: BodyOnGet.Body is the request body, but a GET route has no request body", false},
		{"a Body on DELETE", func(a *bites.App) { here(); a.Public().Delete("/x", ok[BodyOnGet]) },
			"DELETE /x: BodyOnGet.Body is the request body, but a DELETE route has no request body", false},
		{"a Body on HEAD", func(a *bites.App) { here(); a.Public().Head("/x", ok[BodyOnGet]) },
			"HEAD /x: BodyOnGet.Body is the request body, but a HEAD route has no request body", false},
		{"a field with no source and no Provider", func(a *bites.App) { here(); a.Public().Get("/x", ok[WithAuth]) },
			"GET /x: WithAuth.Auth has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide", false},
		{"an Input that is not a struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[int]) },
			"GET /x: the handler's input must be a struct whose fields say where each value comes from (a path, query, header or cookie tag, a field named Body or Form, or a provided type), not int", false},
		{"an Input that is a pointer", func(a *bites.App) { here(); a.Public().Get("/x", ok[*GetUser]) },
			"GET /x: the handler takes *bites_test.GetUser, a pointer; an Input is taken by value, because a pointer cannot say whether nil meant absent or null (use Opt[T] or Null[T] for a field)", false},
		{"a binding tag deep in a Body list", func(a *bites.App) { here(); a.Public().Post("/x", ok[tagBindingDeep]) },
			`POST /x: tagBindingDeep.Body.Lines.Qty has a binding tag, which bites does not read: bites reads rules from a validate tag, in the same words: validate:"min=1,max=200"`, false},
		{"a source tag written twice", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[tagPath]) },
			"GET /x/{id}: tagPath.ID: its tag `path:\"id\" path:\"id\"` has the key path twice, and Go reads only the first: write each key once", false},
		{"a minLength tag on a Query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[tagMinLength]) },
			`GET /x: tagMinLength.Q has a minLength tag, which bites does not read: a length is validate:"min=1,max=200"`, false},
		{"a required tag on a Body field", func(a *bites.App) { here(); a.Public().Post("/x", ok[tagRequired]) },
			"POST /x: tagRequired.Body.Note has a required tag, which bites does not read: a plain field is required and an Opt[T] may be absent", false},
		{"a json tag that renames a Query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[tagJSONQuery]) },
			"GET /x: tagJSONQuery.PageSize has a json tag, but json names a member of a JSON Body: a JSON body is one field named Body of a struct type, as Body struct{ Title string `json:\"title\"` }; a field of the Input that is not in the body says where it comes from with path, query, header or cookie, as `query:\"limit\"`", false},
		{"a field named Query that is not a struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[BadSection]) },
			"GET /x: BadSection.Query has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide", false},
		{"a section that is a pointer", func(a *bites.App) { here(); a.Public().Get("/x", ok[PtrSection]) },
			"GET /x: PtrSection.Query is a Query section, which bites no longer reads: a field says where it comes from with its own tag, so write the fields on PtrSection itself (or on a struct it embeds, to share them): Page int `query:\"page\"`; and read them as in.Page, not in.Query.Page", false},
		{"a ,comma on a header slice", func(a *bites.App) { here(); a.Public().Get("/x", ok[CommaHeader]) },
			`GET /x: CommaHeader.Ids has header:"X-Ids,comma", but a header slice is always a comma list, its lines joined as RFC 9110 section 5.3 says: drop ,comma`, false},
		{"a time.Duration in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[DurQuery]) },
			"GET /x: DurQuery.Wait: time.Duration is read as an integer of nanoseconds from every source, so ?timeout=30 would be 30ns and 5s would be refused: take an int field named for its unit (TimeoutSeconds int) and convert it in the handler, or a type of your own with UnmarshalText", false},
		{"a time.Duration in Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[DurBody]) },
			"POST /x: DurBody.Body.Every: time.Duration is read as an integer of nanoseconds from every source, so ?timeout=30 would be 30ns and 5s would be refused: take an int field named for its unit (TimeoutSeconds int) and convert it in the handler, or a type of your own with UnmarshalText", false},
		{"a pointer in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[PtrQuery]) },
			"GET /x: PtrQuery.Page: *int is a pointer; a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]", false},
		{"a Null in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[NullQuery]) },
			"GET /x: NullQuery.Page is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing", false},
		{"an Opt of Null in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[OptNullQuery]) },
			"GET /x: OptNullQuery.Page: an Opt of Null[int] is not allowed in a text value; text has no null", false},
		{"a map in Query whose key is not a string", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapQuery]) },
			"GET /x: MapQuery.Filter: the key of a query map is a string, because it is the text a client writes in the brackets, and int is not: use map[string]string", false},
		{"a map in Path", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[MapPath]) },
			"GET /x/{id}: MapPath.ID is a map, which only a query value reads, as ?id[key]=value; a path holds one value for each name, so give each key its own field", false},
		{"a map in Header", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapHeader]) },
			"GET /x: MapHeader.XFilter is a map, which only a query value reads, as ?X-Filter[key]=value; a header holds one value for each name, so give each key its own field", false},
		{"a map in Cookie", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapCookie]) },
			"GET /x: MapCookie.Filter is a map, which only a query value reads, as ?filter[key]=value; a cookie holds one value for each name, so give each key its own field", false},
		{"a map in a Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[MapForm]) },
			"POST /x: MapForm.Form.Filter is a map, which only a query value reads, as ?filter[key]=value; a form holds one value for each name, so give each key its own field", false},
		{"a map of Opt in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapOfOpt]) },
			"GET /x: MapOfOpt.Filter: a map value cannot be Opt[int], absence means nothing there", false},
		{"a map of lists in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapOfList]) },
			"GET /x: MapOfList.Filter: a query map holds one value for each key, and []string is a slice; a key sent twice is a 400, so there is no list under a key", false},
		{"a map of structs in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapOfStruct]) },
			"GET /x: MapOfStruct.Filter: struct { A int } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a list rule on a map in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapItems]) },
			"GET /x: MapItems.Filter: validate:\"unique\": unique says a list holds no item twice, and bites_test.mapItems, a map, whose keys are distinct already", false},
		{"more maps than a Query holds", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapTooMany]) },
			"GET /x: MapTooMany.E: an Input can hold at most 4 query maps", false},
		{"a struct in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[StructQuery]) },
			"GET /x: StructQuery.Range: struct { From int; To int } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"an Opt in Path", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[OptPath]) },
			"GET /x/{id}: OptPath.ID is an Opt, but a path parameter is always present", false},
		{"an IfMatch in Query", func(a *bites.App) { here(); a.Public().Put("/x", ok[EtagQueryIfMatch]) },
			"PUT /x: EtagQueryIfMatch.IfMatch is an IfMatch, which is the If-Match header, so it belongs in the Header section and not in a Query section", false},
		{"an IfMatch under another name", func(a *bites.App) { here(); a.Public().Put("/x", ok[EtagRenamed]) },
			`PUT /x: EtagRenamed.Match is an IfMatch but its wire name is "Match": an IfMatch reads the If-Match header, so name the field IfMatch and give it no other wire name`, false},
		{"an Opt of IfMatch", func(a *bites.App) { here(); a.Public().Put("/x", ok[EtagOptIfMatch]) },
			"PUT /x: EtagOptIfMatch.IfMatch is an Opt of IfMatch, but an IfMatch is already absent when the request sent no If-Match: make the field an IfMatch and ask Present() in the handler", false},
		{"a list of IfMatch", func(a *bites.App) { here(); a.Public().Put("/x", ok[EtagListIfMatch]) },
			"PUT /x: EtagListIfMatch.IfMatch is a list of IfMatch, but If-Match is one header whose value is already a list of entity-tags: make the field an IfMatch", false},
		{"a list in Path", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[ListPath]) },
			"GET /x/{id}: ListPath.ID is a list, but a path parameter holds one value", false},
		{"a CSV in Path", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[CSVPath]) },
			`GET /x/{id}: CSVPath.ID has path:"id,comma", but ,comma is read on a query value only: a path holds one value`, false},
		{"a CSV in Cookie", func(a *bites.App) { here(); a.Public().Get("/x", ok[CSVCookie]) },
			`GET /x: CSVCookie.Ids has cookie:"ids,comma", but ,comma is read on a query value only: a cookie holds one value`, false},
		{"a CSV in a Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[CSVForm]) },
			`POST /x: CSVForm.Form.Ids has form:"ids,comma", whose options bites does not read: a form tag is the member's name alone`, false},
		{"a CSV of Opt", func(a *bites.App) { here(); a.Public().Get("/x", ok[CSVOfOpt]) },
			"GET /x: CSVOfOpt.Ids: a list element cannot be Opt[int64], absence means nothing there", false},
		{"a CSV of CSV", func(a *bites.App) { here(); a.Public().Get("/x", ok[CSVOfCSV]) },
			"GET /x: CSVOfCSV.Ids: []int64 is a slice; a slice is filled from repeated keys by the section, so its element type is what decodes from text", false},
		{"a CommaSeparated method that returns false", func(a *bites.App) { here(); a.Public().Get("/x", ok[CSVFalseIn]) },
			`GET /x: CSVFalseIn.Ids: csvFalse has a method CommaSeparated, which bites no longer reads: a list sent as one comma-separated value is a field tagged query:"tags,comma"`, false},
		{"a Defaults method on the Input", func(a *bites.App) { here(); a.Public().Get("/x", ok[InputDefaults]) },
			"GET /x: InputDefaults has a Defaults method, which bites no longer reads: a default is a tag on the field, as `query:\"limit\" default:\"50\"`", false},
		{"a WireNames method on the Input", func(a *bites.App) { here(); a.Public().Get("/x", ok[InputWireNames]) },
			"GET /x: InputWireNames has a WireNames method, which bites no longer reads: the name a client sends is written on the field, as `query:\"page_size\"`, `header:\"X-Token\"` or, in a Form, `form:\"page_size\"`", false},
		{"two fields with one wire name", func(a *bites.App) { here(); a.Public().Get("/x", ok[DupQuery]) },
			`GET /x: DupQuery.PageSize and DupQuery.Page_Size both have the wire name "page_size"`, false},
		{"an unexported field in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[HiddenQuery]) },
			"GET /x: HiddenQuery.page is unexported, so nothing can fill it", false},
		{"an unexported field in a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[HiddenBody]) },
			"POST /x: HiddenBody.Body.secret: it is unexported, so nothing can fill it: give it an exported name, or tag it json:\"-\" to leave it out on purpose", false},
		{"an unexported field in a struct nested in a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[HiddenNested]) },
			"POST /x: hiddenLine.note: it is unexported, so nothing can fill it: give it an exported name, or tag it json:\"-\" to leave it out on purpose", false},
		{"an embedded struct whose other field has no source", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[MixedEmbedIn]) },
			"GET /x/{id}: MixedEmbedIn.mixedSections.Me has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide", false},
		{"a wire name an embedded struct and the Input both tag", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[TwiceEmbedIn]) },
			`GET /x/{id}: TwiceEmbedIn.idPathSection.ID and TwiceEmbedIn.ID both have the wire name "id"`, false},
		{"an embedded pointer in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[EmbedPtrQuery]) },
			"GET /x: EmbedPtrQuery.Paging is an embedded pointer, which cannot be inlined; embed the struct by value", false},
		{"an embedded struct that repeats a wire name", func(a *bites.App) { here(); a.Public().Get("/x", ok[DupEmbed]) },
			`GET /x: DupEmbed.Paging.Page and DupEmbed.Page both have the wire name "page"`, false},
		{"a list of Opt", func(a *bites.App) { here(); a.Public().Get("/x", ok[ListOfOpt]) },
			"GET /x: ListOfOpt.Tags: a list element cannot be Opt[string], absence means nothing there", false},
		{"more lists than a section holds", func(a *bites.App) { here(); a.Public().Get("/x", ok[ManyLists]) },
			"GET /x: ManyLists.I: an Input can hold at most 8 query lists", false},
		{"a Validate that does not return an error", func(a *bites.App) { here(); a.Public().Get("/x", ok[WrongValidate]) },
			"GET /x: WrongValidate has a Validate method of type func() string; it must be func() error on the pointer receiver, func (in *WrongValidate) Validate() error", false},
		{"a Validate with a value receiver", func(a *bites.App) { here(); a.Public().Get("/x", ok[ValueValidate]) },
			"GET /x: ValueValidate.Validate has a value receiver, so it would run on a copy, and bites.Invalid(&in.Field, ...) would point into the copy: declare it func (in *ValueValidate) Validate() error", false},
		{"a Validate on a type nested in the Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[NestedValidate]) },
			"POST /x: NestedValidate.Body.Items[]: bodyWithValidate has a Validate method, but only the Input's Validate runs: move the checks to (*NestedValidate).Validate", false},
		{"a Validate on a section instead of the Input", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyValidate]) },
			"POST /x: BodyValidate.Body has a Validate method, but only the Input's Validate runs: move the checks to (*BodyValidate).Validate", false},
		{"a RawJSON of an interface", func(a *bites.App) { here(); a.Public().Post("/x", ok[RawJSONAnyBody]) },
			"POST /x: RawJSONAnyBody.Body.Style: bites.RawJSON[interface {}] names no shape: an interface has none, so use json.RawMessage for any JSON", false},
		{"a RawJSON of a pointer", func(a *bites.App) { here(); a.Public().Post("/x", ok[RawJSONPtrBody]) },
			"POST /x: RawJSONPtrBody.Body.Style: bites.RawJSON[*int]: null is already accepted, so name the type itself, RawJSON[int]", false},
		{"a RawJSON of free-form JSON", func(a *bites.App) { here(); a.Public().Post("/x", ok[RawJSONFreeBody]) },
			"POST /x: RawJSONFreeBody.Body.Style: bites.RawJSON[encoding/json/jsontext.Value]: T is itself free-form JSON; use json.RawMessage, or name the shape the value has", false},
		{"a multipleOf tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMultipleOf]) },
			`POST /x: TagMultipleOf.Body.N has a multipleOf tag, which bites does not read: a step is validate:"multipleof=0.01"`, false},
		{"a uniqueItems tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueItems]) },
			`POST /x: TagUniqueItems.Body.L has a uniqueItems tag, which bites does not read: a list that holds no value twice is validate:"unique"`, false},
		{"a minProperties tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinProperties]) },
			`POST /x: TagMinProperties.Body.M has a minProperties tag, which bites does not read: a map's count is validate:"min=1,max=10"`, false},
		{"a pointer in Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyPtr]) },
			"POST /x: BodyPtr.Body.Note: a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]", false},
		{"a Body field that decodes itself and has no registered schema", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyStamp]) },
			`POST /x: BodyStamp.Body.At: bites_test.stamp decodes itself through its own UnmarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"a Body list whose elements decode themselves and have no registered schema", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyStamps]) },
			`POST /x: BodyStamps.Body.Ats[]: bites_test.stamp decodes itself through its own UnmarshalJSON, so the API document cannot see its shape and would describe it as {}: register it with JSONSchemaOf[bites_test.stamp](JSONSchema{Type: ..., Format: ...}), or, for a type of your own, give it a method func (bites_test.stamp) JSONSchema() JSONSchema, or state JSONSchema{Type: "any"} if it really is free-form JSON`, false},
		{"an interface in Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyAny]) },
			"POST /x: BodyAny.Body.Extra: a field of interface type cannot be decoded", false},
		{"a Body that is a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyString]) },
			"POST /x: BodyString.Body is string; a Body is a struct, slice or map (read as JSON), a struct with an XMLName field (read as XML), []byte, Raw[T], Upload or BodyReader, and a form is a Form section beside it", false},
		{"a Form of an int", func(a *bites.App) { here(); a.Public().Post("/x", ok[FormOfInt]) },
			"POST /x: FormOfInt.Form is int; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", false},
		{"a Form of an Opt", func(a *bites.App) { here(); a.Public().Post("/x", ok[FormOfOpt]) },
			"POST /x: FormOfOpt.Form is Opt[int]; a Form is a struct whose fields are the form fields, and a field that may be missing is an Opt inside it", false},
		{"a Form with a struct field", func(a *bites.App) { here(); a.Public().Post("/x", ok[FormNested]) },
			"POST /x: FormNested.Form.Inner: struct { A string } is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a Form with a Null field", func(a *bites.App) { here(); a.Public().Post("/x", ok[FormNull]) },
			"POST /x: FormNull.Form.N is a Null; text has no null, so the type would promise a state no request can produce: use Opt[T] for a value that may be missing", false},
		{"a Form on a GET", func(a *bites.App) { here(); a.Public().Get("/x", ok[FormOfInt]) },
			"GET /x: FormOfInt.Form is the request body, but a GET route has no request body", false},
		{"a pointer to a Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[FormPtr]) },
			"POST /x: FormPtr.Form is a pointer; a section is a struct taken by value, and a pointer cannot say whether nil meant absent or null", false},
		{"a Body that is an Opt of a scalar", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyOpt]) },
			"POST /x: BodyOpt.Body is Opt[string]; an Opt Body is a JSON body that may be absent, so it holds a struct, slice or map", false},
		{"a Body that is an Opt of a Raw", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyOptRaw]) },
			"POST /x: BodyOptRaw.Body is Opt[Raw[struct { N int }]]; an Opt Body is a JSON body that may be absent, and a Raw[struct { N int }] is a Body of its own: give it without Opt", false},
		{"an Upload route with no MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadIn]) },
			"POST /x: UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)", false},
		{"an Upload route with timeout and in-flight limits but no MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadIn], bites.BodyTimeout(time.Minute)) },
			"POST /x: UploadIn.Body is an Upload, but the route has no MaxBody: how much a route may receive is the application's decision (an avatar wants 2 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)", false},
		{"a BodyReader route with no MaxBody", func(a *bites.App) { here(); a.Public().Put("/x", ok[BodyReaderIn]) },
			"PUT /x: BodyReaderIn.Body is a BodyReader, but the route has no MaxBody: how much a route may receive is the application's decision (a part wants 8 MiB, a video 2 GiB), so there is no default; give the route MaxBody(n)", false},
		{"a BodyReader on a GET route", func(a *bites.App) { here(); a.Public().Get("/x", ok[BodyReaderIn], bites.MaxBody(1<<20)) },
			"GET /x: BodyReaderIn.Body is the request body, but a GET route has no request body", false},
		{"a BodyReader as a field of a JSON body", func(a *bites.App) { here(); a.Public().Put("/x", ok[BodyReaderInJSON], bites.MaxBody(1<<20)) },
			"PUT /x: BodyReaderInJSON.Body holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body", false},
		{"an Upload on a GET route", func(a *bites.App) { here(); a.Public().Get("/x", ok[UploadIn], bites.MaxBody(1<<20)) },
			"GET /x: UploadIn.Body is the request body, but a GET route has no request body", false},
		{"an Upload as a field of a JSON body", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInJSON], bites.MaxBody(1<<20)) },
			"POST /x: UploadInJSON.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"a list of Uploads as the Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInList], bites.MaxBody(1<<20)) },
			"POST /x: UploadInList.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"an Upload in a text section", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInQuery], bites.MaxBody(1<<20)) },
			"POST /x: UploadInQuery.File: bites.Upload is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a Form on a GET route whose file would make it multipart", func(a *bites.App) { here(); a.Public().Get("/x", ok[FormWithFile], bites.MaxBody(1<<20)) },
			"GET /x: FormWithFile.Form is the request body, but a GET route has no request body", false},
		{"an Input with both a Body and a Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[BodyAndForm]) },
			"POST /x: BodyAndForm has both BodyAndForm.Body and BodyAndForm.Form, and a request has one body: keep Form for a form (urlencoded, or multipart when it holds a file), or Body for JSON, Raw[T], []byte, Upload or BodyReader", false},
		{"a FormFile in a Query", func(a *bites.App) { here(); a.Public().Post("/x", ok[QueryFile]) },
			"POST /x: QueryFile.Cover is a FormFile outside a Form; a file is a part of a multipart body, so make it a member of the Input's Form field", false},
		{"a FormFile in a Header", func(a *bites.App) { here(); a.Public().Post("/x", ok[HeaderFile]) },
			"POST /x: HeaderFile.Cover is a FormFile outside a Form; a file is a part of a multipart body, so make it a member of the Input's Form field", false},
		{"a FormFile in a JSON body", func(a *bites.App) { here(); a.Public().Post("/x", ok[JSONFile]) },
			"POST /x: JSONFile.Body.Cover is a FormFile in a JSON body; a file is a part of a multipart body, so move the fields to the Input's Form field, which is read as multipart/form-data when it holds a file", false},
		{"a pointer to a FormFile", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPPtrFile], bites.MaxBody(1<<20)) },
			"POST /x: MPPtrFile.Form.Cover is a *bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a map of FormFile", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPMapFile], bites.MaxBody(1<<20)) },
			"POST /x: MPMapFile.Form.Cover is a map[string]bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"an array of FormFile", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPArrayFile], bites.MaxBody(1<<20)) },
			"POST /x: MPArrayFile.Form.Cover is a [2]bites.FormFile; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"an Opt of a slice of FormFile", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPOptList], bites.MaxBody(1<<20)) },
			"POST /x: MPOptList.Form.Cover is a bites.Opt[[]bites.FormFile]; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a slice of Opt of FormFile", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPListOpt], bites.MaxBody(1<<20)) },
			"POST /x: MPListOpt.Form.Cover is a []bites.Opt[bites.FormFile]; a file field is a FormFile, an Opt of one, or a slice of one", false},
		{"a []byte as a file field", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPBytes], bites.MaxBody(1<<20)) },
			"POST /x: MPBytes.Form.Cover is a []uint8; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"a multipart.FileHeader as a file field", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPHeader], bites.MaxBody(1<<20)) },
			"POST /x: MPHeader.Form.Cover is a *multipart.FileHeader; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"an io.Reader as a file field", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPReader], bites.MaxBody(1<<20)) },
			"POST /x: MPReader.Form.Cover is a io.Reader; a file field is a FormFile, an Opt of one, or a slice of one (bites has no multipart.FileHeader; FormFile.Open returns the reader)", false},
		{"a file type that embeds FormFile, as earlier versions read", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPWrapped], bites.MaxBody(1<<20)) },
			`POST /x: MPWrapped.Form.Cover is a wrappedFile, a struct that embeds FormFile, which bites no longer reads: a file member is a bites.FormFile (or an Opt or a slice of one) whose rules are its validate tag, as validate:"accept=image/png image/jpeg,maxsize=5MiB", in place of the Accept, MaxSize and Dimensions methods`, false},
		{"a Form and an Upload in one Input", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPAndUpload], bites.MaxBody(1<<20)) },
			"POST /x: MPAndUpload.Other has type Upload, which reads the request body, but only the field named Body is the body: rename it Body", false},
		{"a default for a path parameter", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[DefPathIn]) },
			"GET /x/{id}: DefPathIn.defPathParams.ID has a default, but a path parameter is always present", false},
		{"a Defaults method on a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[DefBodyIn]) },
			"POST /x: DefBodyIn.Body: defBodyType has a Defaults method, but a JSON Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query", false},
		{"a Defaults method on a type nested in a JSON Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[DefNestedIn]) },
			"POST /x: DefNestedIn.Body: defInnerBody has a Defaults method, but a JSON Body does not read it: use Opt[T] and Or in the handler, or a Form section, whose fields are read like a Query", false},
		{"the request view with a source tag", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[struct {
				Request bites.Request `header:"X-A"`
			}])
		},
			"GET /x: struct { Request bites.Request \"header:\\\"X-A\\\"\" }.Request is bites.Request, the request view the framework fills, so its tag `header:\"X-A\"` is read by nothing: drop it, and read a header, a cookie or a query value through a field of its own with that tag", false},
		{"the request view with a json tag", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewJSONTag]) },
			"GET /x: ViewJSONTag.Request is bites.Request, the request view the framework fills, so its tag `json:\"r\"` is read by nothing: drop it, and read a header, a cookie or a query value through a field of its own with that tag", false},
		{"a pointer to the request view", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewPtr]) },
			"GET /x: ViewPtr.Request is *bites.Request, but the request view is always there and is taken by value: write Request bites.Request", false},
		{"an Opt of the request view", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewOpt]) },
			"GET /x: ViewOpt.Request is bites.Opt[bites.Request], but the request view is always there and is taken by value: write Request bites.Request", false},
		{"the request view named Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[ViewBody]) },
			"POST /x: ViewBody.Body is bites.Request, but a field named Body is the request body: name the field Request", false},
		{"the request view inside a Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[struct{ Body []bites.Request }]) },
			"POST /x: struct { Body []bites.Request }.Body holds a bites.Request, which is the request view and is no part of a body: put Request bites.Request on the Input itself, beside Body", false},
		{"the request view inside a Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[ViewForm]) },
			"POST /x: ViewForm.Form holds a bites.Request, which is the request view and is no part of a body: put Request bites.Request on the Input itself, beside Form", false},
		{"the request view as the whole Input", func(a *bites.App) { here(); a.Public().Get("/x", ok[bites.Request]) },
			"GET /x: the handler takes bites.Request as its Input, which is a field of an Input, not the Input: take struct{ Request bites.Request }, or a named struct with that field", false},
		{"a Provider of a pointer to the request view", func(a *bites.App) {
			here()
			a.Provide(func(context.Context, struct{}) (*bites.Request, error) { return nil, nil })
		}, "app: Provide[*bites.Request]: Request is the request view, which the framework gives to an Input field, a Provider or a policy that asks for it; provide a type of your own", false},
	})
}

type hiddenLine struct {
	Qty  int
	note string
}

type mixedSections struct {
	ID int `path:"id"`
	Me string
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

// The rows of a rule name a located error is given (FieldError.WithRule): refused at the call.
func TestAMalformedOrReservedRuleNameOfALocatedErrorIsRefusedAtTheCall(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"WithRule with a name that is not snake_case", func(*bites.App) {
			bites.InvalidAt("body.sku", "no such product").WithRule(at("Unknown SKU"))
		},
			`FieldError.WithRule: "Unknown SKU" is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as "unknown_sku"`, false},
		{"WithRule with an empty name", func(*bites.App) {
			bites.InvalidAt("body.sku", "no such product").WithRule(at(""))
		},
			`FieldError.WithRule: "" is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as "unknown_sku"`, false},
		{"WithRule with one of the framework's own codes", func(*bites.App) {
			bites.InvalidAt("body.sku", "no such product").WithRule(at("length"))
		},
			`FieldError.WithRule: "length" is one of the framework's own rule codes, which a client reads with bounds a custom check does not send: give your own name, such as "length_invalid"`, false},
	})
}

// The rows whose Input carries a rule tag, which wire.ParseFieldRules reads (wave 1A).
func TestEveryMistakeInAnInputsRuleTagsIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	bites.NeedsRuleTags(t)
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"a map with a default", func(a *bites.App) { here(); a.Public().Get("/x", ok[MapDefault]) },
			"GET /x: MapDefault.mapDefaultQuery.Filter: default:\"a\": a map has no default: a map default would be one map shared by every request or a copy made for each", false},
		{"a default for an Opt", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefOptIn]) },
			`GET /x: DefOptIn.defOptQuery.Limit: default:"5": a default removes the absence an Opt exists to report: make the field a plain int`, false},
		{"a default for a list", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefListIn]) },
			`GET /x: DefListIn.defListQuery.Tags: default:"a": a list has no default: a list default would be one slice shared by every request or a copy made for each`, false},
		{"a default for a comma-separated list", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefCSVIn]) },
			`GET /x: DefCSVIn.defCSVQuery.Stages: default:"1,2": a list has no default: a list default would be one slice shared by every request or a copy made for each`, false},
		{"a default outside its type's Range", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefRangeIn]) },
			`GET /x: DefRangeIn.defRangeQuery.Limit has default:"500", which its own type or rules refuse: expected an integer between 1 and 100`, false},
		{"a default that is not one of its enum's Values", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefEnumIn]) },
			`GET /x: DefEnumIn.defEnumQuery.Sort has default:"up", which its own type or rules refuse: expected one of: risk, due, name`, false},
		{"a default that is not a value of its type", func(a *bites.App) { here(); a.Public().Get("/x", ok[DefIntIn]) },
			`GET /x: DefIntIn.defIntQuery.N has default:"ten", which its own type or rules refuse: expected an integer`, false},
		{"a multipart Form with more than 8 lists", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPNineLists], bites.MaxBody(1<<20)) },
			"POST /x: MPNineLists.Form.I: a Form can hold at most 8 lists", false},
		{"a MaxBody smaller than what the Form's files and fields derive", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPSized], bites.MaxBody(1<<20)) },
			"POST /x: MPSized.Form: the route is given MaxBody(1048576), but a valid request to this form can be 1703936 bytes (the maxsize of its files, 1048576 bytes of text by Limits.MaxFormBytes when it has a text field, and 1024 bytes of framing for each of 128 parts by MaxParts): leave MaxBody off the route so it is derived, or give at least MaxBody(1703936)", false},
		{"a list of files with no max on a route with no MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPListNoMax]) },
			`POST /x: MPListNoMax.Form.Pics is a list of files with no count, so how many files it holds, and the most the route may receive, cannot be derived from MPListNoMax.Form: state the most it holds with validate:"max=4" on the field, or give the route MaxBody`, false},
		{"a maxsize over the route's MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPSizeBig], bites.MaxBody(1<<20)) },
			"POST /x: MPSizeBig.Form.Cover: maxsize is 2097152 bytes, above the route's MaxBody(1048576), so a file of that size could never arrive: lower maxsize, or leave MaxBody off the route so it is derived", false},
		{"pixel bounds on a file whose accept the standard library cannot measure", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPDimsNoAccept], bites.MaxBody(1<<20)) },
			`POST /x: MPDimsNoAccept.Form.Cover: validate:"maxsize=1MiB,width=1-100,height=1-100": width and height are read from a PNG, a JPEG or a GIF: accept only those (accept=image/png image/jpeg image/gif), since another file's pixels cannot be counted`, false},
	})
}
