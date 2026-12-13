package bad

import (
	"context"

	"github.com/nevindra/bites"
)

type Line struct {
	SKU string
	Qty int `json:"quantity"`
}

type Shared struct {
	Limit int `query:"limit"`
}

type Order struct {
	Shared
	Tenant string   `header:"X-Tenant"`
	Tags   []string `query:"tags"`
	Body   struct {
		Items  []Line
		Note   string `json:"note_text"`
		Meta   map[string]string
		Nested bites.Opt[struct{ Deep string }]
	}
}

type Upload struct {
	Form struct {
		Name string `form:"name"`
		File bites.FormFile
	}
}

func (o *Order) Validate() error {
	return bites.InvalidAt("body.missing", "x") // want invalid-at "no member \"missing\""
}

func place(ctx context.Context, in Order) (bites.NoContent, error) {
	ok := []string{"body", "body.items", "body.items[2].sku", "body.items[0].quantity", "body.note_text",
		"body.meta.any", "body.nested.deep", "query.limit", "query.tags[1]", "header.x-tenant"}
	_ = ok
	switch {
	case in.Tenant == "":
		return bites.NoContent{}, bites.InvalidAt("header.x-tenant", "x")
	case in.Limit == 0:
		return bites.NoContent{}, bites.InvalidAt("query.limit", "x")
	case in.Limit == 1:
		return bites.NoContent{}, bites.InvalidAt("body.items[2].qty", "x") // want invalid-at "no member \"qty\""
	case in.Limit == 2:
		return bites.NoContent{}, bites.InvalidAt("body.items[0].quantity", "x")
	case in.Limit == 3:
		return bites.NoContent{}, bites.InvalidAt("query.lmit", "x") // want invalid-at "its query fields are"
	case in.Limit == 4:
		return bites.NoContent{}, bites.InvalidAt("body.items.sku", "x") // want invalid-at "name an element first"
	case in.Limit == 5:
		return bites.NoContent{}, bites.InvalidAt("path.id", "x") // want invalid-at "no field tagged path"
	case in.Limit == 6:
		return bites.NoContent{}, bites.InvalidAt("form.name", "x") // want invalid-at "no Form field"
	case in.Limit == 7:
		return bites.NoContent{}, bites.InvalidAt("bodyy.items", "x") // want invalid-at "starts with path"
	}
	return bites.NoContent{}, bites.InvalidAt("body.meta.key", "x")
}

func upload(ctx context.Context, in Upload) (bites.NoContent, error) {
	if in.Form.Name == "" {
		return bites.NoContent{}, bites.InvalidAt("form.name", "x")
	}
	return bites.NoContent{}, bites.InvalidAt("form.title", "x") // want invalid-at "no member \"title\""
}

func invalids(app *bites.App) {
	r := app.Public()
	r.Post("/orders", place)
	r.Post("/uploads", upload)
}
