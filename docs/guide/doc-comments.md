# Writing descriptions as doc comments

**Write a field's description once, as a doc comment, and `bites-doc` generates the `Descriptions` and `DeprecatedFields` methods the API document reads.**

**Reference:** [`bites-doc`](../reference/tools.md#bites-doc) · **Design:** [OpenAPI](../design/openapi.md)

[The OpenAPI document](./openapi.md) takes a field's description from its doc comment. Go does not keep comments in the binary, so a generator turns them into methods. Registration reads them and checks them against the fields the codec reads.

**Public:** a comment on a field is read by whoever reads the API document. Write for the client. [Keep a note about the code under `Internal:`](#keep-a-note-out-of-the-document).

The comment is the one spelling. You do not write those methods yourself, and `bites-doc` refuses a package that does.

An application made by [`bites new`](./new-application.md) already has the `go:generate` line, the generated file and the test that keeps it current.

## Write the comment, add one line

Comment the fields, and put a `go:generate` line in the package:

<!-- compiles: decls -->
```go
//go:generate go run github.com/nevindra/bites/cmd/bites-doc

// ListPosts is the Input of the list of posts.
type ListPosts struct {
	// Page counts from 1.
	Page int `query:"page"`
	// Tag keeps the posts that have it.
	Tag bites.Opt[string] `query:"tag"`
}
```

`go generate ./...` writes `bites_descriptions_gen.go` beside the sources:

<!-- compiles: decls -->
```go
func (ListPosts) Descriptions() map[string]string {
	return map[string]string{
		"Page": "Page counts from 1.",
		"Tag":  "Tag keeps the posts that have it.",
	}
}
```

The document then has those sentences on the `page` and `tag` parameters.

- A comment after the field on the same line counts too, when there is none above it.
- A blank line between a comment and its field cuts them apart. That comment is not read.
- The text is kept as Go style writes it, so the field's name stays in front.
- The lines of a paragraph are joined into one string.
- The structure of a comment is kept as Markdown, which the tools that show the document render: a blank line between paragraphs, a list (`- item`, `1. item`) and an indented code block.

<!-- compiles: decls -->
```go
type Order struct {
	// Status is the state of the order:
	//
	//   - open, which can still change;
	//   - shipped, which cannot.
	Status string
}
```

## Keep a note out of the document

Start a paragraph with `Internal:`. It and everything after it, to the end of the comment, stay in the source:

<!-- compiles: decls -->
```go
type Invoice struct {
	// Total is the amount due, in cents.
	//
	// Internal: the ledger rounds half up, so never add the lines here.
	//
	// This paragraph is left out too.
	Total int
}
```

- A `Deprecated:` paragraph after it still marks the field and is still published.
- A field whose whole comment is internal has no description.
- An empty comment line (`//`) must come before `Internal:`. Without it, the line joins the paragraph above and is published.
- [`config.Load`](./configuration.md) follows the same rule for its usage text.

`bites-doc` names on standard error what looks meant to stay in and does not: `internal:`, `INTERNAL:`, `Internal note:`, or `Internal:` inside a paragraph.

## Mark a field deprecated

A paragraph of the comment that starts with `Deprecated:`, the convention of `go doc`, marks the field deprecated in the document (`deprecated: true` on the parameter or the property). The paragraph stays in the description, so a client sees why and what to use instead:

<!-- compiles: decls -->
```go
type Person struct {
	// Nick is the name the person had before Name.
	//
	// Deprecated: use Name.
	Nick string
}
```

A deprecated field is still accepted and still sent. The document only says so. `Deprecated()` on a route deprecates the whole operation.

## Comment the fields of an anonymous body

A `Body` or a `Form` written as an unnamed struct is described too. The generator writes the comments of its fields, at any depth of unnamed structs, in the `Descriptions` of the Input that holds it, under the dotted name from that Input:

<!-- compiles: decls -->
```go
type CreateNote struct {
	Body struct {
		// Title is the headline.
		Title string `validate:"min=1,max=200"`
		Meta  struct {
			// Pinned keeps the note at the top.
			Pinned bool
		}
	}
}
```

The Input's `Descriptions` then has `"Body.Title"` and `"Body.Meta.Pinned"`. A `Deprecated:` paragraph puts the dotted name in `DeprecatedFields`.

- Registration checks each dotted name against the fields of the unnamed structs, as it checks any name. A comment on a field that is not on the wire, or a name left behind by a rename, is refused with the fields there are.
- A `Body` of a named type describes its own fields. Write the comment on the field of that type. A dotted name that reaches into it is refused.
- Only a field named `Body` or `Form` gets this. A comment on a field of any other unnamed struct (a `Meta struct{...}` of a response) reaches no document, and `bites-doc` says so on standard error, naming the type to declare.

## What it describes, and what it tells you

Every named struct type in the package with a documented, exported field gets a method. Unexported and domain types are included.

- The fields of a same-package struct it embeds by value get one too, as the codec reads them.
- An embedded struct that has a `json` name is a field of its own, and its fields stay with it.
- An embedded struct from another package describes itself, if that package runs `bites-doc`.
- A comment on an embedded field describes nothing.
- A field with `json:"-"` is not on the wire, so a comment on it is reported and left out.
- A type defined from a struct (`type B A`) has no descriptions, and is reported. Write `type B struct{ A }`.
- A file the build leaves out (`//go:build ignore`, another system's `_GOOS` name) is not read.
- Indent a list as Go does (`//   - one`). At the margin, `// - one` is part of the paragraph.
- A settings struct for [`config.Load`](./configuration.md) gets its methods like any other. `Load` shows each description under its setting in the `-h` usage, and marks a deprecated one.

A struct that declares `Descriptions` or `DeprecatedFields` by hand makes `bites-doc` fail, naming the type and the file. Delete the method and write the comments.

Registration still checks the result against the wire. If you rename a field and forget to regenerate, the stale key names a field that no longer exists. The app refuses to start, naming the route and the line.

## Describe only some types

To leave domain types alone, name the types to describe:

```go
//go:generate go run github.com/nevindra/bites/cmd/bites-doc -types ListPosts,CreateNote
```

- Only the named types get a method. The fields of a same-package struct that one embeds by value are still described in it.
- The hand-written method check applies to the named types only.
- A name that matches no struct of the package is ignored without a note. Check the spelling.
- Give `-check` the same `-types`, or it reports the file as out of date.

## Keep the generated file current

A comment edited without `go generate` leaves the document with the old text. `bites-doc -check` writes nothing and exits 1 when the file is not what the comments give. It says which methods differ and what to run:

```text
bites-doc: bites_descriptions_gen.go is out of date (NoteBody.Descriptions has other text): a doc comment was edited, or a field was renamed, added or removed, without regenerating, so the API document would show the old text; run `go generate ./...` in the package (or `go run github.com/nevindra/bites/cmd/bites-doc` in .) and commit the result
```

The application `bites new` writes runs it in a test, `TestTheGeneratedDescriptionsAreUpToDate`, so the stale file is a red `go test`. For another package, the same test is one function:

<!-- compiles: decls -->
```go
func TestTheGeneratedDescriptionsAreUpToDate(t *testing.T) {
	if out, err := exec.Command("go", "run", "github.com/nevindra/bites/cmd/bites-doc", "-check").CombinedOutput(); err != nil {
		t.Fatalf("%s\n%v", out, err)
	}
}
```

[`examples/described`](../../examples/described/described.go) is a package that does all of this, and a test builds its document.

The prose of an operation (`Summary`, `Description`, `Tag`) is still given as route options. The generator describes fields only.
