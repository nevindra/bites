package bites_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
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

// The Inputs of the rows for refusals that say what to write (issue #191).
type (
	OneofQuoted struct {
		City string `query:"city" validate:"oneof='New York' Paris"`
	}
	OneofCommas struct {
		State string `query:"state" validate:"oneof=draft,published"`
	}
	AcceptCommas struct {
		Form struct {
			Pic bites.FormFile `form:"pic" validate:"accept=image/png,image/jpeg,maxsize=1MiB"`
		}
	}
	BytesQuery struct {
		B []byte `query:"b"`
	}
	BytesHeader struct {
		B bites.Opt[[]byte] `header:"X-B"`
	}
	ArrayQuery struct {
		N [3]int `query:"n"`
	}
	ArrayPath struct {
		N [2]int `path:"n"`
	}
	PagingSec struct {
		Limit int `query:"limit"`
	}
	NamedPage    struct{ Paging PagingSec }
	FourMistakes struct {
		A string         `query:"a" validate:"mx=3"`
		B *int           `query:"b"`
		C string         `quary:"c"`
		D bites.Opt[int] `query:"d" validate:"required"`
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
			"GET /x: BodyOnGet.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
		{"a Body on DELETE", func(a *bites.App) { here(); a.Public().Delete("/x", ok[BodyOnGet]) },
			"DELETE /x: BodyOnGet.Body is the request body, but a DELETE route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
		{"a Body on HEAD", func(a *bites.App) { here(); a.Public().Head("/x", ok[BodyOnGet]) },
			"HEAD /x: BodyOnGet.Body is the request body, but a HEAD route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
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
		{"a readOnly tag on a Body field", func(a *bites.App) { here(); a.Public().Post("/x", ok[tagReadOnly]) },
			`POST /x: tagReadOnly.Body.ID has a readOnly tag, which bites does not read: a Body member only the server sends is validate:"readonly"`, false},
		{"a doc tag on a Body field", func(a *bites.App) { here(); a.Public().Post("/x", ok[tagDoc]) },
			"POST /x: tagDoc.Body.ID has a doc tag, which bites does not read: a field's description is its doc comment, read by bites-doc", false},
		{"an enum tag on an answer", func(a *bites.App) { here(); a.Public().Get("/x", answers[tagEnumAnswer]) },
			`GET /x: tagEnumAnswer.State has a enum tag, which bites does not read: the values a field may hold are validate:"oneof=draft published"`, false},
		{"a maxLength tag on an answer", func(a *bites.App) { here(); a.Public().Get("/x", answers[tagLengthAnswer]) },
			"GET /x: tagLengthAnswer.Name has a maxLength tag, which bites does not read: an answer's bounds are not checked, and the API document does not state them: drop the tag, or write it as a validate tag if the type is a Body too", false},
		{"a misspelled tag on an answer", func(a *bites.App) { here(); a.Public().Get("/x", answers[tagNearAnswer]) },
			"GET /x: tagNearAnswer.State has a validat tag, which bites does not read; did you mean validate? A member of an answer takes json, validate, pattern or example", false},
		{"a header field beside the Body of an answer", func(a *bites.App) { here(); a.Public().Get("/x", answers[tagHeaderAnswer]) },
			`GET /x: tagHeaderAnswer.ETag has header:"ETag" beside a Body, but an answer is written whole as JSON, both members in it: return bites.OK[T] with the value of Body as its Body and the header in its Header`, false},
		{"a query tag on a WebSocket message", func(a *bites.App) {
			here()
			a.Public().WebSocket("/x", func(context.Context, struct{}, *bites.Socket[string]) (bites.Inbox[tagQueryMessage], error) {
				return bites.Inbox[tagQueryMessage]{}, nil
			})
		},
			`WebSocket /x: tagQueryMessage.Room has a query tag, but a member of a message takes its name from json, not query: write json:"room", or move the field onto the Input, which is read from the handshake`, false},
		{"a json tag that renames a Query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[tagJSONQuery]) },
			"GET /x: tagJSONQuery.PageSize has a json tag, but json names a member of a JSON Body: a JSON body is one field named Body of a struct type, as Body struct{ Title string `json:\"title\"` }; a field of the Input that is not in the body says where it comes from with path, query, header or cookie, as `query:\"limit\"`", false},
		{"a field named Query that is not a struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[BadSection]) },
			"GET /x: BadSection.Query has no source: give it a path, query, header or cookie tag, name it Body or Form, or provide its type string with app.Provide", false},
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
			"POST /x: BodyAny.Body.Extra: a field of interface type cannot be decoded; use json.RawMessage for a member whose shape the route does not state", false},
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
			"GET /x: FormOfInt.Form is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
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
			"GET /x: BodyReaderIn.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
		{"a BodyReader as a field of a JSON body", func(a *bites.App) { here(); a.Public().Put("/x", ok[BodyReaderInJSON], bites.MaxBody(1<<20)) },
			"PUT /x: BodyReaderInJSON.Body holds a BodyReader; a BodyReader is the whole Body, read as it arrives, not a field of a JSON body", false},
		{"an Upload on a GET route", func(a *bites.App) { here(); a.Public().Get("/x", ok[UploadIn], bites.MaxBody(1<<20)) },
			"GET /x: UploadIn.Body is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
		{"an Upload as a field of a JSON body", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInJSON], bites.MaxBody(1<<20)) },
			"POST /x: UploadInJSON.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"a list of Uploads as the Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInList], bites.MaxBody(1<<20)) },
			"POST /x: UploadInList.Body holds an Upload; an Upload is the whole Body, read part by part, not a field of a JSON body", false},
		{"an Upload in a text section", func(a *bites.App) { here(); a.Public().Post("/x", ok[UploadInQuery], bites.MaxBody(1<<20)) },
			"POST /x: UploadInQuery.File: bites.Upload is a struct; text holds one scalar, give it an UnmarshalText method or use a type of its own", false},
		{"a Form on a GET route whose file would make it multipart", func(a *bites.App) { here(); a.Public().Get("/x", ok[FormWithFile], bites.MaxBody(1<<20)) },
			"GET /x: FormWithFile.Form is the request body, but a GET route has no request body: put the values in the query (a field tagged query:\"name\"), or make the route a POST", false},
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
		{"the request view with a source tag", func(a *bites.App) {
			here()
			a.Public().Get("/x", ok[struct {
				Request bites.Request `header:"X-A"`
			}])
		},
			"GET /x: Input.Request is bites.Request, the request view the framework fills, so its tag `header:\"X-A\"` is read by nothing: drop it, and read a header, a cookie or a query value through a field of its own with that tag", false},
		{"the request view with a json tag", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewJSONTag]) },
			"GET /x: ViewJSONTag.Request is bites.Request, the request view the framework fills, so its tag `json:\"r\"` is read by nothing: drop it, and read a header, a cookie or a query value through a field of its own with that tag", false},
		{"a pointer to the request view", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewPtr]) },
			"GET /x: ViewPtr.Request is *bites.Request, but the request view is always there and is taken by value: write Request bites.Request", false},
		{"an Opt of the request view", func(a *bites.App) { here(); a.Public().Get("/x", ok[ViewOpt]) },
			"GET /x: ViewOpt.Request is bites.Opt[bites.Request], but the request view is always there and is taken by value: write Request bites.Request", false},
		{"the request view named Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[ViewBody]) },
			"POST /x: ViewBody.Body is bites.Request, but a field named Body is the request body: name the field Request", false},
		{"the request view inside a Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[struct{ Body []bites.Request }]) },
			"POST /x: Input.Body holds a bites.Request, which is the request view and is no part of a body: put Request bites.Request on the Input itself, beside Body", false},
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
			"FieldError.WithRule: \"Unknown SKU\" is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as \"unknown_sku\"\n\tcalled at refusal_input_test.go:%d", true},
		{"WithRule with an empty name", func(*bites.App) {
			bites.InvalidAt("body.sku", "no such product").WithRule(at(""))
		},
			"FieldError.WithRule: \"\" is not a rule name: use 1 to 64 bytes of lower-case letters, digits and underscores, starting with a letter, such as \"unknown_sku\"\n\tcalled at refusal_input_test.go:%d", true},
		{"WithRule with one of the framework's own codes", func(*bites.App) {
			bites.InvalidAt("body.sku", "no such product").WithRule(at("length"))
		},
			"FieldError.WithRule: \"length\" is one of the framework's own rule codes, which a client reads with bounds a custom check does not send: give your own name, such as \"length_invalid\"\n\tcalled at refusal_input_test.go:%d", true},
	})
}

type nestedEmbInner struct {
	Q string `query:"q"`
}

type nestedEmbOuter struct {
	*nestedEmbInner
}

type nestedEmbIn struct {
	nestedEmbOuter
}

func TestANestedEmbeddedPointerToASourceStructIsRefusedAtRegistration(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"nested embedded pointer to source struct", func(a *bites.App) { here(); a.Public().Get("/x", ok[nestedEmbIn]) },
			"GET /x: nestedEmbIn.nestedEmbOuter.nestedEmbInner is an embedded pointer, which cannot be inlined; embed the struct by value", false},
	})
}

// The rows whose Input carries a rule tag, which wire.ParseFieldRules reads (wave 1A).
func TestEveryMistakeInAnInputsRuleTagsIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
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
			`POST /x: MPListNoMax.Form.Pics is a list of files with no max, so how many files it holds, and the most the route may receive, cannot be derived from MPListNoMax.Form: state the most it holds with validate:"max=4" on the field, or give the route MaxBody`, false},
		{"a list of files with a min and no max on a route with no MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPListMinNoMax]) },
			`POST /x: MPListMinNoMax.Form.Pics is a list of files with no max, so how many files it holds, and the most the route may receive, cannot be derived from MPListMinNoMax.Form: state the most it holds with validate:"max=4" on the field, or give the route MaxBody`, false},
		{"a maxsize over the route's MaxBody", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPSizeBig], bites.MaxBody(1<<20)) },
			"POST /x: MPSizeBig.Form.Cover: maxsize is 2097152 bytes, above the route's MaxBody(1048576), so a file of that size could never arrive: lower maxsize, or leave MaxBody off the route so it is derived", false},
		{"pixel bounds on a file whose accept the standard library cannot measure", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPDimsNoAccept], bites.MaxBody(1<<20)) },
			`POST /x: MPDimsNoAccept.Form.Cover: validate:"maxsize=1MiB,width=1-100,height=1-100": width and height are read from a PNG, a JPEG or a GIF: accept only those (accept=image/png image/jpeg image/gif), since another file's pixels cannot be counted`, false},
		{"a Form member that is a list of itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[MPCycList]) },
			"POST /x: MPCycList.Form.Q: bites_test.cycList is a slice; a slice is filled from repeated keys by the section, so its element type is what decodes from text", false},
		{"a oneof value with a space written in quotes", func(a *bites.App) { here(); a.Public().Get("/x", ok[OneofQuoted]) },
			`GET /x: OneofQuoted.City: validate:"oneof='New York' Paris": oneof values are separated by spaces and take no quotes, so a value with a space or a quote cannot be listed: name the values in a pattern instead, as pattern:"^(New York|Paris)$"`, false},
		{"a oneof list written with commas", func(a *bites.App) { here(); a.Public().Get("/x", ok[OneofCommas]) },
			`GET /x: OneofCommas.State: validate:"oneof=draft,published": published is not a rule: the values of oneof are separated by spaces, not commas: write oneof=draft published`, false},
		{"an accept list written with commas", func(a *bites.App) { here(); a.Public().Post("/x", ok[AcceptCommas]) },
			`POST /x: AcceptCommas.Form.Pic: validate:"accept=image/png,image/jpeg,maxsize=1MiB": image/jpeg is not a rule: the values of accept are separated by spaces, not commas: write accept=image/png image/jpeg`, false},
		{"a []byte query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[BytesQuery]) },
			"GET /x: BytesQuery.B is []byte, which a query value cannot fill: text is a string, so write string (and decode it in the handler), or a type of your own with UnmarshalText", false},
		{"a []byte header field", func(a *bites.App) { here(); a.Public().Get("/x", ok[BytesHeader]) },
			"GET /x: BytesHeader.B is []byte, which a header value cannot fill: text is a string, so write string (and decode it in the handler), or a type of your own with UnmarshalText", false},
		{"an array query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[ArrayQuery]) },
			`GET /x: ArrayQuery.N is [3]int, an array, which no text value fills: write []int (a repeated key, or a header's comma list) with validate:"len=3"`, false},
		{"an array path field", func(a *bites.App) { here(); a.Public().Get("/x/{n}", ok[ArrayPath]) },
			"GET /x/{n}: ArrayPath.N is [2]int, an array, but a path parameter holds one value: give each one its own wildcard and field", false},
		{"a named struct of tagged fields", func(a *bites.App) { here(); a.Public().Get("/x", ok[NamedPage]) },
			"GET /x: NamedPage.Paging is PagingSec, a struct of tagged fields, but a named field reads none of them: embed it, writing PagingSec with no field name, so that its fields join the Input", false},
		{"an anonymous Input is called Input", func(a *bites.App) {
			here()
			a.Public().Get("/x", func(context.Context, struct {
				N *int `query:"n"`
			}) (bites.NoContent, error) {
				return bites.NoContent{}, nil
			})
		},
			"GET /x: Input.N: *int is a pointer; a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]", false},
		{"four mistakes of one Input are listed at once", func(a *bites.App) { here(); a.Public().Get("/x", ok[FourMistakes]) },
			"bites: 4 mistakes in the registration:" +
				"\n1. GET /x: FourMistakes.A: validate:\"mx=3\": mx is not a rule: did you mean max? (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)\n\tregistered at refusal_input_test.go:%[1]d" +
				"\n2. GET /x: FourMistakes.B: *int is a pointer; a pointer cannot say whether nil meant absent or null, use Opt[T] or Null[T]\n\tregistered at refusal_input_test.go:%[1]d" +
				"\n3. GET /x: FourMistakes.C has a quary tag, which bites does not read; did you mean query? An Input field takes path, query, header, cookie, validate, pattern, default or example\n\tregistered at refusal_input_test.go:%[1]d" +
				"\n4. GET /x: FourMistakes.D: validate:\"required\": required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list\n\tregistered at refusal_input_test.go:%[1]d", true},
	})
}

// The rows of the refusal table of ADR 0007 for the rule tags of a field (validate, pattern and
// example, ADR 0021 and ADR 0020), for a type that still declares one of the rule methods that are
// no longer read, and for a type's Descriptions, DeprecatedFields and JSONSchema. The harness
// (here, at, the runner and the shared fixtures) is refusal_test.go.

type (
	nullVariantUnion struct {
		A bites.Opt[struct{ N int }]
		B bites.Opt[bites.Null[struct{ M int }]]
	}
	omittedEmbed struct{ Kept int }
)

func (nullVariantUnion) Discriminator() string { return "type" }

// The Inputs of the tag rows: one field each, whose tag is the mistake its row names.
type (
	TagTypo struct {
		Slug string `query:"slug" validate:"mx=40"`
	}
	TagSlugish struct {
		Body struct {
			Name string `validate:"slugish"`
		}
	}
	TagGte struct {
		Page int `query:"page" validate:"gte=1"`
	}
	TagLte struct {
		Body struct {
			Qty int `validate:"lte=99"`
		}
	}
	TagRequired struct {
		Body struct {
			Name string `validate:"required,max=40"`
		}
	}
	TagOmitempty struct {
		Sort string `query:"sort" validate:"omitempty,oneof=asc desc"`
	}
	TagCrossField struct {
		Body struct {
			Password string `validate:"eqfield=Confirm"`
		}
	}
	TagKeys struct {
		Filter map[string]string `query:"filter" validate:"dive,keys,oneof=a b,endkeys"`
	}
	TagTwice struct {
		Body struct {
			Name string `validate:"max=4,max=5"`
		}
	}
	TagNoArg struct {
		Body struct {
			Name string `validate:"max"`
		}
	}
	TagArg struct {
		Body struct {
			Tags []string `validate:"unique=true"`
		}
	}
	TagEmpty struct {
		Body struct {
			Name string `validate:""`
		}
	}
	TagComma struct {
		Body struct {
			Name string `validate:"min=1,,max=4"`
		}
	}
	TagMinAboveMax struct {
		Body struct {
			Name string `validate:"min=5,max=2"`
		}
	}
	TagMinAboveMaxQuery struct {
		Name string `query:"name" validate:"min=5,max=2"`
	}
	TagMaxZero struct {
		Body struct {
			Name string `validate:"max=0"`
		}
	}
	TagLenAndMin struct {
		Body struct {
			Code string `validate:"len=4,min=1"`
		}
	}
	TagLengthText struct {
		Body struct {
			Name string `validate:"max=ten"`
		}
	}
	TagLengthNeg struct {
		Body struct {
			Name string `validate:"min=-1"`
		}
	}
	TagMinOnBool struct {
		Body struct {
			On bool `validate:"min=1"`
		}
	}
	TagItemsBackwards struct {
		Body struct {
			Tags []string `validate:"min=4,max=2"`
		}
	}
	TagItemsZero struct {
		Body struct {
			Tags []string `validate:"max=0"`
		}
	}
	TagItemsBackwardsQuery struct {
		Tags []string `query:"tags" validate:"min=4,max=2"`
	}
	TagMembersBackwards struct {
		Body struct {
			Meta map[string]string `validate:"min=3,max=1"`
		}
	}
	TagMinOnBytes struct {
		Body struct {
			Blob []byte `validate:"min=1"`
		}
	}
	TagMinOnStruct struct {
		Body struct {
			Addr struct{ City string } `validate:"min=1"`
		}
	}
	TagOnText struct {
		Body struct {
			At bites.Date `validate:"min=1"`
		}
	}
	TagNarrowInt struct {
		Body struct {
			N int8 `validate:"max=300"`
		}
	}
	TagIntBackwards struct {
		Body struct {
			N int `validate:"min=9,max=1"`
		}
	}
	TagIntFraction struct {
		Body struct {
			N int `validate:"min=0.5"`
		}
	}
	TagGtOnInt struct {
		Body struct {
			N int `validate:"gt=0"`
		}
	}
	TagGtAndMin struct {
		Body struct {
			F float64 `validate:"gt=0,min=1"`
		}
	}
	TagLtAndMax struct {
		Body struct {
			F float64 `validate:"lt=1,max=1"`
		}
	}
	TagGtLtEmpty struct {
		Body struct {
			F float64 `validate:"gt=1,lt=1"`
		}
	}
	TagGtOnString struct {
		Body struct {
			S string `validate:"gt=1"`
		}
	}
	TagNaN struct {
		Body struct {
			F float64 `validate:"lt=NaN"`
		}
	}
	TagInf struct {
		Body struct {
			F float64 `validate:"max=+Inf"`
		}
	}
	TagFloatBackwards struct {
		Body struct {
			F float64 `validate:"min=5,max=1.5"`
		}
	}
	TagWideFloat32 struct {
		Body struct {
			F float32 `validate:"max=1e39"`
		}
	}
	TagMulZero struct {
		Body struct {
			N int `validate:"multipleof=0"`
		}
	}
	TagMulOne struct {
		Body struct {
			N int `validate:"multipleof=1"`
		}
	}
	TagMulNeg struct {
		Body struct {
			F float64 `validate:"multipleof=-0.5"`
		}
	}
	TagMulOnString struct {
		Body struct {
			S string `validate:"multipleof=2"`
		}
	}
	TagMulOnBool struct {
		Body struct {
			B bool `validate:"multipleof=2"`
		}
	}
	TagMulNoneIn struct {
		Body struct {
			N int `validate:"min=1,max=4,multipleof=5"`
		}
	}
	TagMulFloatNoneIn struct {
		Body struct {
			F float64 `validate:"min=0.1,max=0.4,multipleof=0.5"`
		}
	}
	TagUintNegative struct {
		Body struct {
			N uint16 `validate:"min=-1"`
		}
	}
	TagUintWide struct {
		Body struct {
			N uint8 `validate:"max=300"`
		}
	}
	TagUintHuge struct {
		Body struct {
			N uint64 `validate:"max=18446744073709551615"`
		}
	}
	TagUintZeroMin struct {
		Body struct {
			N uint `validate:"min=0"`
		}
	}
	TagNullVariant struct {
		Body struct{ Frame nullVariantUnion }
	}
	TagEmbeddedOmit struct {
		Body struct {
			omittedEmbed `json:",omitempty"`
		}
	}
	TagMulOnList struct {
		Body struct {
			L []int `validate:"multipleof=2"`
		}
	}
	TagUniqueOnMap struct {
		Body struct {
			M map[string]string `validate:"unique"`
		}
	}
	TagUniqueOnString struct {
		Body struct {
			S string `validate:"unique"`
		}
	}
	TagUniqueOfStructs struct {
		Body struct {
			L []struct{ A string } `validate:"unique"`
		}
	}
	TagUniqueOnBytes struct {
		Body struct {
			B []byte `validate:"unique"`
		}
	}
	TagUniqueOnInt struct {
		Body struct {
			N int `validate:"unique"`
		}
	}
	TagOneofEmpty struct {
		Kind string `query:"kind" validate:"oneof="`
	}
	TagOneofTwice struct {
		Kind string `query:"kind" validate:"oneof=a b a"`
	}
	TagOneofIntWord struct {
		Body struct {
			N int `validate:"oneof=1 two"`
		}
	}
	TagOneofAndMax struct {
		Body struct {
			S string `validate:"oneof=a b,max=3"`
		}
	}
	TagOneofFloat struct {
		Body struct {
			F float64 `validate:"oneof=1 2"`
		}
	}
	TagFormatOnInt struct {
		Body struct {
			N int `validate:"email"`
		}
	}
	TagFormatOnList struct {
		Body struct {
			L []string `validate:"email"`
		}
	}
	TagFormatAndOneof struct {
		Body struct {
			S string `validate:"uuid,oneof=a"`
		}
	}
	TagFormatOnText struct {
		Body struct {
			At bites.Date `validate:"hostname"`
		}
	}
	TagTwoFormats struct {
		Body struct {
			S string `validate:"email,url"`
		}
	}
	TagFormatOut struct {
		L []string `validate:"email"`
	}
	TagDiveOnString struct {
		Body struct {
			S string `validate:"dive,max=3"`
		}
	}
	TagDiveEmpty struct {
		Body struct {
			L []string `validate:"max=3,dive"`
		}
	}
	TagReadOnlyQuery struct {
		ID string `query:"id" validate:"readonly"`
	}
	TagReadOnlyDive struct {
		Body struct {
			L []string `validate:"dive,readonly"`
		}
	}
	TagPatternEmpty struct {
		Body struct {
			S string `pattern:""`
		}
	}
	TagPatternBroken struct {
		Body struct {
			S string `pattern:"(ab"`
		}
	}
	TagPatternDot struct {
		Body struct {
			S string `pattern:"^.+$"`
		}
	}
	TagPatternSpace struct {
		Body struct {
			S string `pattern:"^\\s*$"`
		}
	}
	TagPatternNamed struct {
		Body struct {
			S string `pattern:"(?P<year>\\d{4})"`
		}
	}
	TagPatternFlag struct {
		Body struct {
			S string `pattern:"(?i)abc"`
		}
	}
	TagPatternTextAnchor struct {
		Body struct {
			S string `pattern:"\\Aabc\\z"`
		}
	}
	TagPatternPosix struct {
		Body struct {
			S string `pattern:"^[[:alpha:]]+$"`
		}
	}
	TagPatternScript struct {
		Body struct {
			S string `pattern:"^\\pL+$"`
		}
	}
	TagPatternBrace struct {
		Body struct {
			S string `pattern:"a{"`
		}
	}
	TagPatternClassRange struct {
		Body struct {
			S string `pattern:"[\\d-x]"`
		}
	}
	TagPatternAnchorRepeat struct {
		Body struct {
			S string `pattern:"^*a"`
		}
	}
	TagPatternOnInt struct {
		Body struct {
			N int32 `pattern:"^a$"`
		}
	}
	TagPatternAndOneof struct {
		Body struct {
			S string `validate:"oneof=a" pattern:"^a$"`
		}
	}
	TagPatternOnText struct {
		Body struct {
			At bites.Date `pattern:"^a$"`
		}
	}
	TagExampleBody struct {
		Body struct {
			H string `validate:"min=3,max=12" example:"ab"`
		}
	}
	TagExampleQuery struct {
		H string `query:"h" validate:"min=3,max=12" example:"ab"`
	}
	TagExampleNotJSON struct {
		Body struct {
			N int `example:"seven"`
		}
	}
	TagExampleQueryInt struct {
		N int `query:"n" example:"seven"`
	}
)

// Types that still declare a rule method that is no longer read: each is refused, naming the tag
// that states the same rule.
type (
	oldLength        string
	oldRange         int
	oldFloatRange    float64
	oldItems         []string
	oldMembers       map[string]string
	oldMultipleOf    int
	oldExclusive     float64
	oldUnique        []string
	oldPattern       string
	oldFormat        string
	oldOwnFormat     string
	oldValues        string
	oldEmptyValues   string
	oldCheck         string
	oldPtrCheck      string
	oldExample       string
	oldPanicky       string
	oldStruct        struct{ City string }
	checkReturnsBool string
	exampleOfString  string
)

func (oldLength) Length() (int, int)            { return 3, 40 }
func (oldRange) Range() (int64, int64)          { return 1, 99 }
func (oldFloatRange) Range() (float64, float64) { return 0, 1.5 }
func (oldItems) Items() (int, int)              { return 1, 5 }
func (oldMembers) Members() (int, int)          { return 1, 2 }
func (oldMultipleOf) MultipleOf() int64         { return 5 }
func (oldExclusive) ExclusiveMin() float64      { return 0 }
func (oldUnique) Unique() bool                  { return true }
func (oldPattern) Pattern() string              { return `^[a-z]+\d$` }
func (oldFormat) Format() string                { return "email" }
func (oldOwnFormat) Format() string             { return "port" }
func (oldValues) Values() []oldValues           { return []oldValues{"asc", "desc"} }
func (oldEmptyValues) Values() []oldEmptyValues { return nil }
func (oldCheck) Check() error                   { return nil }
func (*oldPtrCheck) Check() error               { return nil }
func (oldExample) Example() oldExample          { return "ayu_k" }
func (oldPanicky) Example() oldPanicky          { panic("no example today") }
func (oldStruct) Example() oldStruct            { return oldStruct{City: "Bandung"} }
func (checkReturnsBool) Check() bool            { return true }
func (exampleOfString) Example() string         { return "x" }

type (
	OldLengthIn struct {
		Slug oldLength `query:"slug"`
	}
	OldRangeIn      struct{ Body struct{ N oldRange } }
	OldFloatRangeIn struct{ Body struct{ F oldFloatRange } }
	OldItemsIn      struct{ Body struct{ L oldItems } }
	OldItemsQueryIn struct {
		L oldItems `query:"l"`
	}
	OldMembersIn    struct{ Body struct{ M oldMembers } }
	OldMultipleOfIn struct{ Body struct{ N oldMultipleOf } }
	OldExclusiveIn  struct{ Body struct{ F oldExclusive } }
	OldUniqueIn     struct{ Body struct{ L oldUnique } }
	OldPatternIn    struct{ Body struct{ S oldPattern } }
	OldFormatIn     struct{ Body struct{ S oldFormat } }
	OldOwnFormatIn  struct{ Body struct{ S oldOwnFormat } }
	OldValuesIn     struct {
		Sort oldValues `query:"sort"`
	}
	OldEmptyValuesIn struct {
		Kind oldEmptyValues `query:"kind"`
	}
	OldCheckIn    struct{ Body struct{ S oldCheck } }
	OldPtrCheckIn struct{ Body struct{ S oldPtrCheck } }
	OldExampleIn  struct {
		H oldExample `query:"h"`
	}
	OldPanickyIn    struct{ Body struct{ H oldPanicky } }
	OldStructIn     struct{ Body struct{ A oldStruct } }
	OldListElemIn   struct{ Body struct{ L []oldLength } }
	OldResponse     struct{ S oldFormat }
	DomainMethodsIn struct {
		Body struct {
			S checkReturnsBool
			E exampleOfString
		}
	}
)

type (
	typoBody    struct{ Name string }
	typoOut     struct{ Total int }
	TypoBodyIn  struct{ Body typoBody }
	TypoQueryIn struct{ typoQuery }
	typoQuery   struct {
		Page int `query:"page"`
	}
)

func (typoBody) Descriptions() map[string]string  { return map[string]string{"Nmae": "x", "Name": "ok"} }
func (typoOut) Descriptions() map[string]string   { return map[string]string{"Totl": "x"} }
func (typoQuery) Descriptions() map[string]string { return map[string]string{"Pag": "x"} }

type EmbeddedTypoIn struct{ typoQuery }

type (
	AnonKeyTypoIn struct {
		Body struct{ Title string }
	}
	AnonDeprecatedTypoIn struct {
		Body struct{ Title string }
	}
	AnonInnerTypoIn struct {
		Body struct{ Inner struct{ N int } }
	}
	AnonNamedBodyIn struct{ Body typoNamedBody }
	AnonNoSectionIn struct {
		Body struct{ Title string }
	}
	AnonOtherHeadIn struct {
		Page int `query:"page"`
		Body struct{ Title string }
	}
	AnonFormTypoIn struct {
		Form struct{ Title string }
	}
	typoNamedBody struct{ Title string }
)

func (AnonKeyTypoIn) Descriptions() map[string]string { return map[string]string{"Body.Titel": "x"} }
func (AnonDeprecatedTypoIn) DeprecatedFields() []string {
	return []string{"Body.Titel"}
}
func (AnonInnerTypoIn) Descriptions() map[string]string {
	return map[string]string{"Body.Inner.M": "x"}
}
func (AnonNamedBodyIn) Descriptions() map[string]string { return map[string]string{"Body.Title": "x"} }
func (AnonNoSectionIn) Descriptions() map[string]string { return map[string]string{"Title": "x"} }
func (AnonOtherHeadIn) Descriptions() map[string]string { return map[string]string{"Query.Page": "x"} }
func (AnonFormTypoIn) Descriptions() map[string]string  { return map[string]string{"Form.Titel": "x"} }

func typoOutOut(context.Context, Empty) (typoOut, error) { return typoOut{}, nil }

func TestEveryMistakeInARuleTagIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"a word that is not a rule, one edit from one", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagTypo]) },
			"GET /x: TagTypo.Slug: validate:\"mx=40\": mx is not a rule: did you mean max? (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)", false},
		{"a word that is not a rule and near none", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagSlugish]) },
			"POST /x: TagSlugish.Body.Name: validate:\"slugish\": slugish is not a rule (the rules: min, max, len, gt, lt, multipleof, oneof, unique, dive, readonly, email, url, uri, uuid, hostname, ipv4, ipv6, ip, date, datetime, accept, maxsize, width, height)", false},
		{"gte, which bites writes min", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagGte]) },
			"GET /x: TagGte.Page: validate:\"gte=1\": gte is not a rule bites reads: bites bounds are inclusive and have one word each: write min=1", false},
		{"lte, which bites writes max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLte]) },
			"POST /x: TagLte.Body.Qty: validate:\"lte=99\": lte is not a rule bites reads: bites bounds are inclusive and have one word each: write max=99", false},
		{"required, which a plain field already is", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagRequired]) },
			"POST /x: TagRequired.Body.Name: validate:\"required,max=40\": required is not a rule bites reads: a plain field must be present and an Opt[T] may be absent, so drop required, and write min=1 to refuse an empty string or list", false},
		{"omitempty, which an Opt states", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOmitempty]) },
			"GET /x: TagOmitempty.Sort: validate:\"omitempty,oneof=asc desc\": omitempty is not a rule bites reads: a plain field is required, an Opt[T] may be absent: drop omitempty and make the field an Opt[T] if it may be left out", false},
		{"a rule across fields", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagCrossField]) },
			"POST /x: TagCrossField.Body.Password: validate:\"eqfield=Confirm\": eqfield is a rule across fields, which a tag does not state: check it in the Input's Validate", false},
		{"keys, which a map's key type states", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagKeys]) },
			"GET /x: TagKeys.Filter: validate:\"dive,keys,oneof=a b,endkeys\": keys is not a rule bites reads: the keys of a map are its key type's to check: give the map a key type that decodes itself, or check the keys in the Input's Validate", false},
		{"a rule written twice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagTwice]) },
			"POST /x: TagTwice.Body.Name: validate:\"max=4,max=5\": max is written twice: state each rule once", false},
		{"a rule that takes an argument written without one", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNoArg]) },
			"POST /x: TagNoArg.Body.Name: validate:\"max\": max takes an argument: write max=10", false},
		{"a rule that takes no argument written with one", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagArg]) },
			"POST /x: TagArg.Body.Tags: validate:\"unique=true\": unique takes no argument: write unique alone", false},
		{"an empty validate tag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagEmpty]) },
			"POST /x: TagEmpty.Body.Name: validate:\"\": an empty tag states no rule: remove it", false},
		{"two commas with no rule between", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagComma]) },
			"POST /x: TagComma.Body.Name: validate:\"min=1,,max=4\": an empty rule between two commas: remove the extra comma", false},
		{"a min above the max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinAboveMax]) },
			"POST /x: TagMinAboveMax.Body.Name: validate:\"min=5,max=2\": min=5 is above max=2, so no value could be valid", false},
		{"a min above the max, in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagMinAboveMaxQuery]) },
			"GET /x: TagMinAboveMaxQuery.Name: validate:\"min=5,max=2\": min=5 is above max=2, so no value could be valid", false},
		{"a max of zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMaxZero]) },
			"POST /x: TagMaxZero.Body.Name: validate:\"max=0\": max=0 allows only an empty value: the most must be at least 1", false},
		{"len beside min", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLenAndMin]) },
			"POST /x: TagLenAndMin.Body.Code: validate:\"len=4,min=1\": len states the exact count of characters, so min and max beside it say nothing more: drop them", false},
		{"a length that is not a number", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLengthText]) },
			"POST /x: TagLengthText.Body.Name: validate:\"max=ten\": max=ten is not a count of characters: write a whole number of 0 or more, as max=10", false},
		{"a negative length", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLengthNeg]) },
			"POST /x: TagLengthNeg.Body.Name: validate:\"min=-1\": min=-1 is not a count of characters: write a whole number of 0 or more, as min=10", false},
		{"min on a bool", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnBool]) },
			"POST /x: TagMinOnBool.Body.On: validate:\"min=1\": min does not fit bool, a bool: min bounds a string's length, a number, or a list's or a map's count: drop it", false},
		{"a count on a list whose min is above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagItemsBackwards]) },
			"POST /x: TagItemsBackwards.Body.Tags: validate:\"min=4,max=2\": min=4 is above max=2, so no value could be valid", false},
		{"a count on a list whose max is zero", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagItemsZero]) },
			"POST /x: TagItemsZero.Body.Tags: validate:\"max=0\": max=0 allows only an empty value: the most must be at least 1", false},
		{"a count on a list, in Query, whose min is above its max", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagItemsBackwardsQuery]) },
			"GET /x: TagItemsBackwardsQuery.Tags: validate:\"min=4,max=2\": min=4 is above max=2, so no value could be valid", false},
		{"a count on a map whose min is above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMembersBackwards]) },
			"POST /x: TagMembersBackwards.Body.Meta: validate:\"min=3,max=1\": min=3 is above max=1, so no value could be valid", false},
		{"a min on a byte slice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnBytes]) },
			"POST /x: TagMinOnBytes.Body.Blob: validate:\"min=1\": min does not fit []uint8, bytes: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"a min on a struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMinOnStruct]) },
			"POST /x: TagMinOnStruct.Body.Addr: validate:\"min=1\": min does not fit struct { City string }, a struct: min bounds a string's length, a number, or a list's or a map's count: drop it", false},
		{"a rule on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOnText]) },
			"POST /x: TagOnText.Body.At: validate:\"min=1\": min does not fit bites.Date, a date: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"an integer bound outside the field's type", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNarrowInt]) },
			"POST /x: TagNarrowInt.Body.N: validate:\"max=300\": max=300 is beyond what int8 can hold (-128 to 127)", false},
		{"an integer min above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagIntBackwards]) },
			"POST /x: TagIntBackwards.Body.N: validate:\"min=9,max=1\": min=9 is above max=1, so no value could be valid", false},
		{"a fractional bound on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagIntFraction]) },
			"POST /x: TagIntFraction.Body.N: validate:\"min=0.5\": min=0.5 is not an integer: write a whole number, as min=10", false},
		{"gt on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtOnInt]) },
			"POST /x: TagGtOnInt.Body.N: validate:\"gt=0\": gt is an exclusive bound, and an integer's bound is stated once, both included: write min=1", false},
		{"gt beside min", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtAndMin]) },
			"POST /x: TagGtAndMin.Body.F: validate:\"gt=0,min=1\": min and gt both bound the least value, and a side is stated once: keep min for an inclusive bound or gt for an exclusive one", false},
		{"lt beside max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagLtAndMax]) },
			"POST /x: TagLtAndMax.Body.F: validate:\"lt=1,max=1\": max and lt both bound the greatest value, and a side is stated once: keep max for an inclusive bound or lt for an exclusive one", false},
		{"gt and lt that leave no value", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtLtEmpty]) },
			"POST /x: TagGtLtEmpty.Body.F: validate:\"gt=1,lt=1\": the least value 1 is not below the greatest 1, so no value could be valid", false},
		{"gt on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagGtOnString]) },
			"POST /x: TagGtOnString.Body.S: validate:\"gt=1\": gt is an exclusive bound of a float, and string, a string: its length is min, max or len, in characters", false},
		{"a NaN bound", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNaN]) },
			"POST /x: TagNaN.Body.F: validate:\"lt=NaN\": lt=NaN is not a finite number: write it in decimal, as lt=0.5", false},
		{"an infinite bound", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagInf]) },
			"POST /x: TagInf.Body.F: validate:\"max=+Inf\": max=+Inf is not a finite number: write it in decimal, as max=0.5", false},
		{"a float min above its max", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFloatBackwards]) },
			"POST /x: TagFloatBackwards.Body.F: validate:\"min=5,max=1.5\": the least value 5 is not below the greatest 1.5, so no value could be valid", false},
		{"a float32 bound outside float32", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagWideFloat32]) },
			"POST /x: TagWideFloat32.Body.F: validate:\"max=1e39\": max=1e39 is beyond what float32 can hold: give a number inside the type's range, or drop it", false},
		{"multipleof=0 on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulZero]) },
			"POST /x: TagMulZero.Body.N: validate:\"multipleof=0\": multipleof=0 is not a step: a step is at least 2", false},
		{"multipleof=1 on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOne]) },
			"POST /x: TagMulOne.Body.N: validate:\"multipleof=1\": multipleof=1 bounds nothing, since every integer is a multiple of 1: drop it", false},
		{"a negative multipleof on a float", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulNeg]) },
			"POST /x: TagMulNeg.Body.F: validate:\"multipleof=-0.5\": multipleof=-0.5 is not a step: a step is greater than 0", false},
		{"multipleof on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnString]) },
			"POST /x: TagMulOnString.Body.S: validate:\"multipleof=2\": multipleof does not fit string, a string: multipleof is the step of a number: drop it", false},
		{"multipleof on a bool", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnBool]) },
			"POST /x: TagMulOnBool.Body.B: validate:\"multipleof=2\": multipleof does not fit bool, a bool: multipleof is the step of a number: drop it", false},
		{"an integer multipleof with bounds that hold no multiple", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulNoneIn]) },
			"POST /x: TagMulNoneIn.Body.N: validate:\"min=1,max=4,multipleof=5\": no integer between 1 and 4 is a multiple of 5, so no value could be valid", false},
		{"a float multipleof with bounds that hold no multiple", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulFloatNoneIn]) },
			"POST /x: TagMulFloatNoneIn.Body.F: validate:\"min=0.1,max=0.4,multipleof=0.5\": no number between 0.1 and 0.4 is a multiple of 0.5, so no value could be valid", false},
		{"a negative bound on an unsigned integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintNegative]) },
			"POST /x: TagUintNegative.Body.N: validate:\"min=-1\": min=-1 is not a non-negative integer: write a whole number of 0 or more, as min=10", false},
		{"a bound beyond an unsigned type", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintWide]) },
			"POST /x: TagUintWide.Body.N: validate:\"max=300\": max=300 is beyond what uint8 can hold (0 to 255)", false},
		{"a bound beyond what a rule can state", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintHuge]) },
			"POST /x: TagUintHuge.Body.N: validate:\"max=18446744073709551615\": max=18446744073709551615 is above 9223372036854775807, the greatest number a rule can state: write one up to that, or check it in the Input's Validate", false},
		{"a lower bound of zero on an unsigned integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUintZeroMin]) },
			"POST /x: TagUintZeroMin.Body.N: validate:\"min=0\": min=0 is the least any value has, so it bounds nothing: drop it", false},
		{"a union variant that is a Null", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagNullVariant]) },
			"POST /x: nullVariantUnion.B: the variant bites.Null[struct { M int }] is an Opt or a Null, but a variant is a struct of fields the union writes with its discriminator, and a variant is absent by not being set: make it Opt[S] of a plain struct S", false},
		{"omitempty on an embedded struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagEmbeddedOmit]) },
			"POST /x: TagEmbeddedOmit.Body.omittedEmbed: json:\",omitempty\": an embedded struct is inlined, so it takes no omitempty or omitzero: drop them and tag the fields of omittedEmbed, or give the embedded struct a name", false},
		{"multipleof on a list", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagMulOnList]) },
			"POST /x: TagMulOnList.Body.L: validate:\"multipleof=2\": multipleof is about one value, and []int, a list: write it after dive to apply it to each element (validate:\"dive,multipleof=2\")", false},
		{"unique on a map", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnMap]) },
			"POST /x: TagUniqueOnMap.Body.M: validate:\"unique\": unique says a list holds no item twice, and map[string]string, a map, whose keys are distinct already", false},
		{"unique on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnString]) },
			"POST /x: TagUniqueOnString.Body.S: validate:\"unique\": unique does not fit string, a string: unique says a list holds no item twice: drop it", false},
		{"unique on a list of structs", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOfStructs]) },
			"POST /x: TagUniqueOfStructs.Body.L: validate:\"unique\": unique cannot be checked on []struct { A string }, a list: its item type struct { A string } is a struct, and only a string, boolean, number, UUID or ULID has an equality a client can be told: state which part of the item must not repeat in the Input's Validate", false},
		{"unique on a byte slice", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnBytes]) },
			"POST /x: TagUniqueOnBytes.Body.B: validate:\"unique\": unique does not fit []uint8, bytes: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"unique on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagUniqueOnInt]) },
			"POST /x: TagUniqueOnInt.Body.N: validate:\"unique\": unique does not fit int, an integer: unique says a list holds no item twice: drop it", false},
		{"a oneof that lists nothing", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOneofEmpty]) },
			"GET /x: TagOneofEmpty.Kind: validate:\"oneof=\": oneof takes an argument: write oneof=a b c", false},
		{"a oneof that lists a value twice", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagOneofTwice]) },
			"GET /x: TagOneofTwice.Kind: validate:\"oneof=a b a\": oneof lists a twice: list each value once", false},
		{"a oneof on an integer that lists a word", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofIntWord]) },
			"POST /x: TagOneofIntWord.Body.N: validate:\"oneof=1 two\": oneof lists two, which is not an integer int can hold", false},
		{"a oneof beside a length", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofAndMax]) },
			"POST /x: TagOneofAndMax.Body.S: validate:\"oneof=a b,max=3\": oneof lists every value a Body member accepts, so a length or a format beside it says nothing more: drop them", false},
		{"a oneof on a float", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagOneofFloat]) },
			"POST /x: TagOneofFloat.Body.F: validate:\"oneof=1 2\": oneof lists the values of a string or an integer, and float64, a float: bound it with min and max", false},
		{"a format on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnInt]) },
			"POST /x: TagFormatOnInt.Body.N: validate:\"email\": email does not fit int, an integer: email is the format of a string: drop it, or make the field a string", false},
		{"a format on a list, without dive", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnList]) },
			"POST /x: TagFormatOnList.Body.L: validate:\"email\": email is about one value, and []string, a list: write it after dive to apply it to each element (validate:\"dive,email\")", false},
		{"a format beside oneof", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatAndOneof]) },
			"POST /x: TagFormatAndOneof.Body.S: validate:\"uuid,oneof=a\": oneof lists every value a Body member accepts, so a length or a format beside it says nothing more: drop them", false},
		{"a format on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagFormatOnText]) },
			"POST /x: TagFormatOnText.Body.At: validate:\"hostname\": hostname does not fit bites.Date, a date: its text is its own to check, in its UnmarshalText or UnmarshalJSON", false},
		{"two formats", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagTwoFormats]) },
			"POST /x: TagTwoFormats.Body.S: validate:\"email,url\": email and url are two formats, and a value has one: keep one", false},
		{"a format in a response", func(a *bites.App) { here(); a.Public().Get("/x", outOf[TagFormatOut]) },
			"GET /x: the output type cannot be written as JSON: TagFormatOut.L: validate:\"email\": email is about one value, and []string, a list: write it after dive to apply it to each element (validate:\"dive,email\")", false},
		{"dive on a string", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagDiveOnString]) },
			"POST /x: TagDiveOnString.Body.S: validate:\"dive,max=3\": dive applies the rules after it to each element of a list or each value of a map, and string, a string is neither", false},
		{"dive followed by no rule", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagDiveEmpty]) },
			"POST /x: TagDiveEmpty.Body.L: validate:\"max=3,dive\": dive is followed by no rule: write the rules of each element after it, or drop dive", false},
		{"readonly in Query", func(a *bites.App) { here(); a.Public().Get("/x", ok[TagReadOnlyQuery]) },
			"GET /x: TagReadOnlyQuery.ID: validate:\"readonly\": readonly marks a Body member only the server sends, and a query field is always read from the request: drop readonly", false},
		{"readonly after dive", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagReadOnlyDive]) },
			"POST /x: TagReadOnlyDive.Body.L: validate:\"dive,readonly\": readonly is about the member, not each of its elements: write it before dive", false},
		{"an empty pattern", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternEmpty]) },
			"POST /x: TagPatternEmpty.Body.S: pattern:\"\": an empty pattern matches every value: remove the tag or write a pattern", false},
		{"a pattern that does not compile", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternBroken]) },
			"POST /x: TagPatternBroken.Body.S: pattern:\"(ab\": does not compile: error parsing regexp: missing closing ): `(ab`", false},
		{"a pattern that uses the dot", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternDot]) },
			"POST /x: TagPatternDot.Body.S: pattern:\"^.+$\": uses ., which RE2 reads as any character but \\n and ECMA-262 as any but \\n, \\r, U+2028 and U+2029: write the class, as [^\\n\\r]", false},
		{"a pattern that uses \\\\s", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternSpace]) },
			"POST /x: TagPatternSpace.Body.S: pattern:\"^\\\\s*$\": uses \\s, which RE2 reads as [\\t\\n\\f\\r ] and ECMA-262 as that and \\v, U+00A0, U+FEFF and the Unicode spaces: write the class, as [ \\t\\n\\r\\f]", false},
		{"a pattern with a (?P<name>) group", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternNamed]) },
			"POST /x: TagPatternNamed.Body.S: pattern:\"(?P<year>\\\\d{4})\": uses a (?P<name>...) group, which ECMA-262 does not have: write (?<name>...) or (...)", false},
		{"a pattern with an inline flag", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternFlag]) },
			"POST /x: TagPatternFlag.Body.S: pattern:\"(?i)abc\": uses a flag or lookaround group (?i, which ECMA-262 does not read as RE2 does: only (?:...) and (?<name>...) are allowed", false},
		{"a pattern with \\\\A and \\\\z", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternTextAnchor]) },
			"POST /x: TagPatternTextAnchor.Body.S: pattern:\"\\\\Aabc\\\\z\": uses the escape \\A, which RE2 and ECMA-262 (with the u flag) do not read alike: only \\d \\D \\w \\W \\b \\B \\t \\n \\r \\f \\v \\xHH, \\p{X} and a backslash before ^$\\.*+?()[]{}|/ are allowed", false},
		{"a pattern with a POSIX class", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternPosix]) },
			"POST /x: TagPatternPosix.Body.S: pattern:\"^[[:alpha:]]+$\": uses a POSIX class like [[:alpha:]], which ECMA-262 does not have: write the range, as a-zA-Z", false},
		{"a pattern with \\\\p without braces", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternScript]) },
			"POST /x: TagPatternScript.Body.S: pattern:\"^\\\\pL+$\": uses \\p other than \\p{L} with a general category name: ECMA-262 has no one-letter \\pL and reads scripts as \\p{Script=Greek}", false},
		{"a pattern with a { that is not a repeat count", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternBrace]) },
			"POST /x: TagPatternBrace.Body.S: pattern:\"a{\": has a { that does not begin a repeat count, which ECMA-262 refuses: write \\{", false},
		{"a pattern with a class escape as a range start", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternClassRange]) },
			"POST /x: TagPatternClassRange.Body.S: pattern:\"[\\\\d-x]\": uses a range with \\d, \\D, \\w or \\W as its start, which ECMA-262 refuses", false},
		{"a pattern that repeats an anchor", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternAnchorRepeat]) },
			"POST /x: TagPatternAnchorRepeat.Body.S: pattern:\"^*a\": repeats an anchor, which ECMA-262 refuses", false},
		{"a pattern on an integer", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternOnInt]) },
			"POST /x: TagPatternOnInt.Body.N: pattern:\"^a$\": a pattern is checked on a string, and the field is int32, an integer", false},
		{"a pattern beside oneof", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternAndOneof]) },
			"POST /x: TagPatternAndOneof.Body.S: pattern:\"^a$\": the field is a oneof, which lists every value it accepts: drop the pattern", false},
		{"a pattern on a type that decodes itself", func(a *bites.App) { here(); a.Public().Post("/x", ok[TagPatternOnText]) },
			"POST /x: TagPatternOnText.Body.At: pattern:\"^a$\": a pattern is checked on a string, and the field is bites.Date, a date", false},
		{"an example its own rules refuse, in a Body", func(a *bites.App) { here(); a.Public().Post("/x", docEcho[TagExampleBody, bites.NoContent]) },
			"POST /x: the API description cannot describe the Body: TagExampleBody.Body.H: example:\"ab\" is refused by the field's own type or rules: must be between 3 and 12 characters: change the example so the field accepts it", false},
		{"an example its own rules refuse, in a Query", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[TagExampleQuery, bites.NoContent]) },
			"GET /x: TagExampleQuery.H has example:\"ab\", which its own type or rules refuse: must be between 3 and 12 characters", false},
		{"an example of a number that is not JSON", func(a *bites.App) { here(); a.Public().Post("/x", docEcho[TagExampleNotJSON, bites.NoContent]) },
			"POST /x: the API description cannot describe the Body: TagExampleNotJSON.Body.N: example:\"seven\" is not JSON, and a Body member that is not a string has its example written as JSON (a number, true, an object or a list)", false},
		{"an example of an integer in a Query that is not one", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[TagExampleQueryInt, bites.NoContent]) },
			"GET /x: TagExampleQueryInt.N has example:\"seven\", which its own type or rules refuse: expected an integer", false},
	})
}

func TestDomainTypesWithOrdinaryMethodNamesAreAccepted(t *testing.T) {
	a := bites.New()
	p := a.Public()
	p.Get("/len", ok[OldLengthIn])
	p.Post("/range", ok[OldRangeIn])
	p.Post("/check", ok[OldCheckIn])
	p.Post("/format", ok[OldFormatIn])
	p.Get("/values", ok[OldValuesIn])
	p.Get("/example", ok[OldExampleIn])
	p.Get("/resp", outOf[OldResponse])
	p.Post("/domain", ok[DomainMethodsIn])
	if err := a.Check(); err != nil {
		t.Fatalf("domain types with ordinary method names were refused: %v", err)
	}
}

func TestEveryMistakeInADescriptionOrADeprecationIsRefusedAtRegistrationWithTheMessageWrittenForIt(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"DeprecatedFields naming a field a Body does not have", func(a *bites.App) {
			here()
			a.Public().Post("/x", docEcho[struct{ Body exStaleDeprecation }, bites.NoContent])
		},
			"POST /x: the API description cannot describe the Body: exStaleDeprecation.DeprecatedFields names Nmae, which is not a field of exStaleDeprecation on the wire (its fields: Name)", false},
		{"DeprecatedFields naming a field a Query does not have", func(a *bites.App) { here(); a.Public().Get("/x", docEcho[struct{ exStaleSection }, bites.NoContent]) },
			"GET /x: exStaleSection.DeprecatedFields names Nmae, which is not a field of exStaleSection (its fields: Name)", false},
		{"a body field description that names no field", func(a *bites.App) { here(); a.Public().Post("/x", ok[TypoBodyIn]) },
			"POST /x: the API description cannot describe the Body: typoBody.Descriptions names Nmae, which is not a field of typoBody on the wire (its fields: Name)", false},
		{"a dotted description that names no field of the anonymous Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonKeyTypoIn]) },
			"POST /x: AnonKeyTypoIn.Descriptions names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)", false},
		{"a dotted deprecation that names no field of the anonymous Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonDeprecatedTypoIn]) },
			"POST /x: AnonDeprecatedTypoIn.DeprecatedFields names Body.Titel, which is not a field of the anonymous Body struct on the wire (its fields: Body.Title)", false},
		{"a dotted description that names no field of an inner anonymous struct", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonInnerTypoIn]) },
			"POST /x: AnonInnerTypoIn.Descriptions names Body.Inner.M, which is not a field of the anonymous Body struct on the wire (its fields: Body.Inner, Body.Inner.N)", false},
		{"a dotted description that names no field of the anonymous Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonFormTypoIn]) },
			"POST /x: AnonFormTypoIn.Descriptions names Form.Titel, which is not a field of the anonymous Form struct on the wire (its fields: Form.Title)", false},
		{"a dotted description for a Body of a named type", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonNamedBodyIn]) },
			"POST /x: AnonNamedBodyIn.Descriptions names Body.Title, but the Body of AnonNamedBodyIn is typoNamedBody, which is not an anonymous struct: a named type describes its own fields (write the comment on the field of typoNamedBody), and Body has no fields of its own", false},
		{"a description of an Input with no text section that names no field of it", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonNoSectionIn]) },
			"POST /x: AnonNoSectionIn.Descriptions names Title, which is not a field of AnonNoSectionIn (its fields: Body)", false},
		{"a dotted description that does not start with Body or Form", func(a *bites.App) { here(); a.Public().Post("/x", ok[AnonOtherHeadIn]) },
			"POST /x: AnonOtherHeadIn.Descriptions names Query.Page, which is not a field of AnonOtherHeadIn (its fields: Page); a name with a dot is Body.<field> or Form.<field>, a field of an anonymous Body or Form struct", false},
		{"a response field description that names no field", func(a *bites.App) { here(); a.Public().Get("/x", typoOutOut) },
			"GET /x: the API description cannot describe the response typoOut: typoOut.Descriptions names Totl, which is not a field of typoOut on the wire (its fields: Total)", false},
		{"an embedded section whose Descriptions names a field it lacks", func(a *bites.App) { here(); a.Public().Get("/x", ok[EmbeddedTypoIn]) },
			"GET /x: typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
		{"a section field description that names no field", func(a *bites.App) { here(); a.Public().Get("/x", ok[TypoQueryIn]) },
			"GET /x: typoQuery.Descriptions names Pag, which is not a field of typoQuery (its fields: Page)", false},
	})
}

// Types whose JSONSchema method is wrong in each way a refusal names (ADR 0076).
type (
	schemaWrongSig struct{ raw []byte }
	schemaNoJSON   struct{ A int }
	schemaInvalid  struct{ raw []byte }
	schemaTwice    struct{ raw []byte }

	OutWrongSig struct{ N schemaWrongSig }
	OutNoJSON   struct{ N schemaNoJSON }
	OutInvalid  struct{ N schemaInvalid }
	OutTwice    struct{ N schemaTwice }
)

func (s schemaWrongSig) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaWrongSig) JSONSchema() string             { return "object" }

func (schemaNoJSON) JSONSchema() bites.JSONSchema { return bites.JSONSchema{Type: "object"} }

func (s schemaInvalid) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaInvalid) JSONSchema() bites.JSONSchema {
	return bites.JSONSchema{Type: "object", Open: true}
}

func (s schemaTwice) MarshalJSON() ([]byte, error) { return s.raw, nil }
func (schemaTwice) JSONSchema() bites.JSONSchema   { return bites.JSONSchema{Type: "object"} }

func TestAJSONSchemaMethodThatCannotBeReadIsRefusedNamingWhatToChange(t *testing.T) {
	for _, c := range []struct {
		name string
		reg  func(*bites.App)
		opts bites.Options
		want string
	}{
		{"a method with another signature", func(a *bites.App) { a.Public().Get("/x", out[OutWrongSig]) }, bites.Options{},
			"GET /x: the output type cannot be written as JSON: OutWrongSig.N: bites_test.schemaWrongSig has a JSONSchema method that is not func() bites.JSONSchema, so it would never be read: change its signature to return the shape its own JSON methods write, or rename it"},
		{"a method on a type with no JSON method", func(a *bites.App) { a.Public().Get("/x", out[OutNoJSON]) }, bites.Options{},
			"GET /x: the output type cannot be written as JSON: OutNoJSON.N: bites_test.schemaNoJSON has a JSONSchema method but no JSON method of its own, so its JSON is written from its fields and the method would hide them: drop the method, or give the type MarshalJSON"},
		{"a method that states a schema that is not valid", func(a *bites.App) { a.Public().Get("/x", out[OutInvalid]) }, bites.Options{},
			`GET /x: the output type cannot be written as JSON: OutInvalid.N: the JSONSchema method of bites_test.schemaInvalid states a schema that is not valid: Open is set but there are no Properties: Open says an object with Properties has members beyond them; for an object whose members are not stated, give Type "object" alone`},
		{"a method and a JSONSchemaOf for the same type", func(a *bites.App) { a.Public().Get("/x", out[OutTwice]) },
			bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[schemaTwice](bites.JSONSchema{Type: "object"})}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				r := recover()
				got := fmt.Sprint(r)
				if c.want == "" {
					c.want = "JSONSchemaOf[schemaTwice]: it states its schema through a JSONSchema method, and a type is described one way: drop the method, or this registration"
				}
				if r == nil || !strings.HasPrefix(got, c.want) {
					t.Fatalf("recovered %q\nwant      %q", got, c.want)
				}
			}()
			app := bites.New(c.opts)
			c.reg(app)
			if err := app.Check(); err != nil {
				panic(err)
			}
		})
	}
}

func TestAPropertyOfAJSONSchemaIsRefusedWhenItHasNoNameTwiceTheNameOrOpenWithNoProperties(t *testing.T) {
	for _, c := range []struct {
		name string
		s    bites.JSONSchema
		want string
	}{
		{"no name", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Schema: bites.JSONSchema{Type: "string"}}}},
			"a property has no Name: give the member's name on the wire"},
		{"a name twice", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "a", Schema: bites.JSONSchema{Type: "string"}}, {Name: "a", Schema: bites.JSONSchema{Type: "string"}}}},
			`the property "a" is listed twice`},
		{"a bad schema inside a property", bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "meta", Schema: bites.JSONSchema{Type: "object", Properties: []bites.JSONProperty{{Name: "n", Schema: bites.JSONSchema{Type: "text"}}}}}}},
			`the type is "text", which is not a JSON type: give one of string, number, integer, boolean, object, array, any (property "meta.n")`},
		{"properties on a string", bites.JSONSchema{Type: "string", Properties: []bites.JSONProperty{{Name: "a", Schema: bites.JSONSchema{Type: "string"}}}},
			`Properties and Open belong to an object, and the type is "string"`},
		{"items on an object", bites.JSONSchema{Type: "object", Items: &bites.JSONSchema{Type: "string"}},
			`Items belongs to an array, and the type is "object"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				got := fmt.Sprint(recover())
				if want := "JSONSchemaOf[stamp]: " + c.want; !strings.HasPrefix(got, want) {
					t.Fatalf("recovered %q\nwant      %q", got, want)
				}
			}()
			bites.New(bites.Options{Types: []bites.TypeInfo{bites.JSONSchemaOf[stamp](c.s)}})
		})
	}
}

// The Inputs of the rows of ADR 0123: a named type whose fields carry different rules.
type (
	SameName      string
	SameNote      string
	SameRulesBody struct {
		Body struct {
			Name SameName `validate:"min=1,max=64"`
		}
	}
	SameRulesQuery struct {
		Name SameName `query:"name"`
	}
	SameRulesNote struct {
		Body struct {
			Note SameNote `validate:"max=200"`
		}
	}
	SameRulesPause struct {
		Body struct {
			Opt bites.Opt[struct {
				Note SameNote `validate:"max=100"`
			}]
		}
	}
)

func TestANamedTypeWhoseFieldsCarryDifferentRulesIsRefusedNamingEveryField(t *testing.T) {
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"a rule on one field of the type and none on another", func(a *bites.App) {
			a.Public().Post("/names", atFirst(ok[SameRulesBody]))
			a.Public().Get("/names", at(ok[SameRulesQuery]))
		}, "the fields of type bites_test.SameName carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of bites_test.SameName and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)" +
			"\n\tPOST /names: SameRulesBody.Body.Name (body.name): validate:\"min=1,max=64\", registered at refusal_input_test.go:%[2]d" +
			"\n\tGET /names: SameRulesQuery.Name (query.name): no rule, registered at refusal_input_test.go:%[1]d", true},
		{"other numbers on a field in an inline struct inside an Opt", func(a *bites.App) {
			a.Public().Post("/notes", atFirst(ok[SameRulesNote]))
			a.Public().Post("/pause", at(ok[SameRulesPause]))
		}, "the fields of type bites_test.SameNote carry different rules, so one accepts a value another refuses: put the same validate and pattern tags on each, or check the value in an UnmarshalText of bites_test.SameNote and drop the tags; a field whose rules differ on purpose takes another type (plain string, or a type of its own)" +
			"\n\tPOST /notes: SameRulesNote.Body.Note (body.note): validate:\"max=200\", registered at refusal_input_test.go:%[2]d" +
			"\n\tPOST /pause: SameRulesPause.Body.Opt.Note (body.opt.note): validate:\"max=100\", registered at refusal_input_test.go:%[1]d", true},
	})
}

func TestJSONSchemaOfAnOptOrANullIsRefusedSinceTheSchemaIsTheValueTypes(t *testing.T) {
	s := bites.JSONSchema{Type: "string"}
	for _, c := range []struct {
		reg  func() bites.TypeInfo
		want string
	}{
		{func() bites.TypeInfo { return bites.JSONSchemaOf[bites.Opt[string]](s) },
			"JSONSchemaOf[Opt[string]]: an Opt and a Null are described by the value they hold: register that type, or drop the registration"},
		{func() bites.TypeInfo { return bites.JSONSchemaOf[bites.Null[string]](s) },
			"JSONSchemaOf[Null[string]]: an Opt and a Null are described by the value they hold: register that type, or drop the registration"},
	} {
		func() {
			defer func() {
				if got := fmt.Sprint(recover()); !strings.HasPrefix(got, c.want) {
					t.Errorf("recovered %q\nwant      %q", got, c.want)
				}
			}()
			bites.New(bites.Options{Types: []bites.TypeInfo{c.reg()}})
		}()
	}
}

// The rows of a rule on a pointer (ADR 0021, ADR 0041): the refusal says the type that takes the tag.
type (
	ptrOneof struct {
		Status *string `validate:"oneof=a b"`
	}
	ptrMin struct {
		Page *int `validate:"min=1"`
	}
	ptrInBody  struct{ Body ptrOneof }
	ptrInQuery struct {
		Status *string `query:"status" validate:"oneof=a b"`
	}
	ptrInPath struct {
		ID *string `path:"id" validate:"min=1"`
	}
	ptrInForm  struct{ Form ptrMin }
	ptrPattern struct {
		Code *string `pattern:"^[a-z]+$"`
	}
	ptrFormat struct {
		Mail *string `validate:"email"`
	}
	ptrList struct {
		Tags *[]string `validate:"max=3,dive,min=1"`
	}
	ptrElements struct {
		Tags []*string `validate:"dive,min=1"`
	}
	ptrValues struct {
		Seats map[string]*int `validate:"dive,min=1"`
	}
	ptrInOpt struct {
		Page bites.Opt[*int] `validate:"min=1"`
	}
	ptrAndGt struct {
		Page *int `validate:"gt=0"`
	}
	ptrToBool struct {
		On *bool `validate:"min=1"`
	}
	ptrEnumTag struct {
		Status *string `enum:"a,b"`
	}
)

func TestARuleOnAPointerIsRefusedWithTheTypeThatTakesTheTag(t *testing.T) {
	const out = "GET /x: the output type cannot be written as JSON: "
	const either = "write bites.Opt[%s] (left out when unset) or bites.Null[%s] (written as null), and keep the tag"
	both := func(s string) string { return strings.ReplaceAll(either, "%s", s) }
	runRefusals(t, "refusal_input_test.go", []refusal{
		{"oneof on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrOneof]) },
			out + `ptrOneof.Status: validate:"oneof=a b": a rule is not read on *string, which holds a pointer: ` + both("string"), false},
		{"min on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrMin]) },
			out + `ptrMin.Page: validate:"min=1": a rule is not read on *int, which holds a pointer: ` + both("int"), false},
		{"a pattern on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrPattern]) },
			out + `ptrPattern.Code: pattern:"^[a-z]+$": a rule is not read on *string, which holds a pointer: ` + both("string"), false},
		{"a format on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrFormat]) },
			out + `ptrFormat.Mail: validate:"email": a rule is not read on *string, which holds a pointer: ` + both("string"), false},
		{"a count and dive on a pointer to a list", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrList]) },
			out + `ptrList.Tags: validate:"max=3,dive,min=1": a rule is not read on *[]string, which holds a pointer: ` + both("[]string"), false},
		{"a rule on the elements of a list of pointers", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrElements]) },
			out + `ptrElements.Tags: validate:"dive,min=1": a rule is not read on []*string, which holds a pointer: write []string, and keep the tag`, false},
		{"a rule on the values of a map of pointers", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrValues]) },
			out + `ptrValues.Seats: validate:"dive,min=1": a rule is not read on map[string]*int, which holds a pointer: write map[string]int, and keep the tag`, false},
		{"a rule on a pointer inside an Opt", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrInOpt]) },
			out + `ptrInOpt.Page: validate:"min=1": a rule is not read on bites.Opt[*int], which holds a pointer: write bites.Opt[int], and keep the tag`, false},
		{"a rule that needs rewriting too", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrAndGt]) },
			out + `ptrAndGt.Page: validate:"gt=0": gt is an exclusive bound, and an integer's bound is stated once, both included: write min=1; and a rule is not read on *int, which holds a pointer: write bites.Opt[int] (left out when unset) or bites.Null[int] (written as null)`, false},
		{"a rule the pointee does not take either", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrToBool]) },
			out + `ptrToBool.On: validate:"min=1": min does not fit *bool: min bounds a string's length, a number, or a list's or a map's count: drop it`, false},
		{"a rule on a pointer of a Body", func(a *bites.App) { here(); a.Public().Post("/x", ok[ptrInBody]) },
			`POST /x: ptrInBody.Body.Status: validate:"oneof=a b": a rule is not read on *string, which holds a pointer: ` + both("string"), false},
		{"a rule on a pointer of a query field", func(a *bites.App) { here(); a.Public().Get("/x", ok[ptrInQuery]) },
			`GET /x: ptrInQuery.Status: validate:"oneof=a b": a rule is not read on *string, which holds a pointer: write bites.Opt[string] (may be left out), and keep the tag`, false},
		{"a rule on a pointer of a path field", func(a *bites.App) { here(); a.Public().Get("/x/{id}", ok[ptrInPath]) },
			`GET /x/{id}: ptrInPath.ID: validate:"min=1": a rule is not read on *string, which holds a pointer: write string, since a path parameter is always present, and keep the tag`, false},
		{"a rule on a pointer of a Form member", func(a *bites.App) { here(); a.Public().Post("/x", ok[ptrInForm]) },
			`POST /x: ptrInForm.Form.Page: validate:"min=1": a rule is not read on *int, which holds a pointer: write bites.Opt[int] (may be left out), and keep the tag`, false},
		{"another framework's enum on a pointer of an answer", func(a *bites.App) { here(); a.Public().Get("/x", outOf[ptrEnumTag]) },
			`GET /x: ptrEnumTag.Status has a enum tag, which bites does not read: the values a field may hold are validate:"oneof=draft published", on a field declared bites.Opt[string] (left out when unset) or bites.Null[string] (written as null), since a rule is not read on *string`, false},
	})
}
