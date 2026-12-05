# The guide's prose against Bun, Hono, TanStack Query, FastAPI and Echo

Measured on 2026-12-05 to decide how the guide is written (ADR 0050, "A guide page is written in one style").

## What was run

`metrics.py` measures a Markdown page's prose with code blocks, tables, headings and front matter removed: sentence and paragraph length (median and p90), parentheses, semicolons, links and ADR citations per 1,000 words, "you/your/we/let's" per 1,000 words, words per heading, and words before the first code block. A paragraph is a blank-line separated block with hard wraps joined, and each list item counts as one.

```sh
python3 -I metrics.py ../../guide/*.md
```

The other frameworks' pages are their source Markdown at the commits on their default branches on 2026-12-05:

- Bun: `docs/runtime/http/server.mdx`, `docs/runtime/http/routing.mdx` (oven-sh/bun). `docs/quickstart.mdx` was left out: its MDX step components skew the counts.
- Hono: `docs/getting-started/basic.md`, `docs/api/routing.md`, `docs/guides/validation.md` (honojs/website).
- TanStack Query: `docs/framework/react/overview.md`, `docs/framework/react/guides/queries.md` (TanStack/query).
- FastAPI: `docs/en/docs/tutorial/first-steps.md`, `path-params.md`, `query-params.md` (fastapi/fastapi), with their `{* ... *}` code includes replaced by the files they include.
- Echo: `site/src/content/docs/guide/{quickstart,routing,binding,request}.md` (labstack/echox). Its pages are short, so it is a weak comparison.

`results.txt` has every page: the guide at 7e04e5c, the guide after the rewrite, and the other frameworks.

## What it found

Median over the pages of each set:

| | guide before | guide after | the others (range) |
|---|---|---|---|
| words per sentence, median / p90 | 20 / 39 | 12 / 21 | 8 to 15 / 11 to 27 |
| words per paragraph, median / p90 | 44.5 / 98 | 21 / 42 | 9 to 17.5 / 18 to 44 |
| ADR citations per 1k words | 7.7 | 0 | 0 |
| semicolons per 1k words | 7.3 | 1.3 | 0 to 3.7 |
| words per heading | 194 | 135 | 17 to 192 |
| words before the first code | 130 | 95 | 3 to 535 |

Before the rewrite, half of the guide's paragraphs (476 of 947) opened with a bold sentence, and the guide cited ADRs 284 times. The longest sentence was 141 words (the rule tags in `validation.md`).

## Limits

These are measures of form, not a reading test with people. The sentence splitter is lexical and the other sets are small (14 pages). The rewrite kept every fact by rule, so the guide's total words fell only from 76k to 72k: the gain is in shape, not length.
