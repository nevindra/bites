package bites

import "github.com/nevindra/bites/internal/wire"

// NamingPolicy turns a Go field name into its wire name (ADR 0011): the JSON member, the query
// parameter, the form field and the API document's property. One is chosen per app with
// Options.Naming; SnakeCase is the default and CamelCase the other one the core ships.
type NamingPolicy func(goName string) string

// SnakeCase is the default naming policy: ItemID is item_id.
func SnakeCase(goName string) string { return wire.SnakeCase(goName) }

// CamelCase is the lowerCamel naming policy: ItemID is itemId.
func CamelCase(goName string) string { return wire.CamelCase(goName) }
