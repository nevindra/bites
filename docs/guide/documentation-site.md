# Building the documentation site

**Render the guide, the reference, the design pages, the ADRs and the roadmap to static HTML with `go run ./cmd/bites-site -out DIR`, which checks every link and publishes nothing.**

**Reference:** [`bites-site`](../reference/tools.md#bites-site) · **Design:** [Documentation tooling](../design/docs-tooling.md)

## Build it

From the repository root:

```sh
go run ./cmd/bites-site -out /tmp/bites-site
```

The site is the documentation's Markdown files, rendered, with the three layers linked as they are on disk. The tool uses the standard library only, so there is nothing to install.

It writes:

- one page for every Markdown file of `docs/`
- `README.md` as `index.html`, and `GLOSSARY.md`
- a stylesheet in `assets/`

Open `/tmp/bites-site/index.html` in a browser, or serve the folder with any static file server. Links are relative, so the folder can be moved or put under a path.

## What it checks

Every link between pages, layers and ADRs is resolved to the page it names. Every `#anchor` is compared with the headings of that page, with the slug rule the documentation tests use.

A link that does not resolve is listed and the build exits **1**. A moved page fails here as it fails `go test`.

## Links to source files

A link to a file that is not documentation, such as a Go source file or a benchmark result, cannot be a page. Give the site the repository's address and those links point there:

```sh
go run ./cmd/bites-site -out site -repo-url https://example.com/owner/bites -branch main
```

Without `-repo-url` the text stays and the target is in its `title`. The build says how many.

## What it leaves out

- No search.
- No syntax highlighting.
- No script.

Each is a dependency or code to ship. Where to publish the site, and whether to keep a copy for each release, is not decided. The tool writes a folder and stops there.
