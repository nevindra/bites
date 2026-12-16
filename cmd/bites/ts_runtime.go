package main

// tsPrelude is the part of the generated file that does not depend on the document: the errors
// a client throws and the options it takes. It is written in the subset of TypeScript that a
// runtime can strip without compiling (no enums, namespaces or parameter properties), so the
// file also runs where types are only erased.
const tsPrelude = `/** One error of an Input, as the 400 of bites lists it. */
export interface FieldError {
  /** Where the value was read, in wire names: path.id, query.page, body.name, header.x-trace-id. */
  location: string;
  message: string;
  /** The machine-readable code of message, when it has one: type, required, length, range, items, nonempty, positive, values, readonly, pattern, multiple, members, unique or format. */
  rule?: string;
  /** The inclusive lower bound of a length, range, items or members rule. */
  min?: number;
  /** The inclusive upper bound of a length, range, items or members rule. */
  max?: number;
  /** The exclusive lower bound of a float range rule, in place of min. */
  exclusive_min?: number;
  /** The exclusive upper bound of a float range rule, in place of max. */
  exclusive_max?: number;
  /** The step of a multiple rule. */
  multiple?: number;
  /** The checked format of a format rule. */
  format?: string;
}

/** A problem+json answer, as the server sent it. Members the document names beyond these are in the index signature. */
export interface Problem {
  type?: string;
  title: string;
  status: number;
  detail?: string;
  instance?: string;
  request_id?: string;
  /** The stable code the application gave the answer with WithCode. */
  code?: string;
  /** Every error of an Input found by a 400, with its location. */
  errors?: FieldError[];
  /** True when the 400 lists fewer errors than were found. */
  truncated?: boolean;
  [member: string]: unknown;
}

/** Thrown for every answer that is not 2xx. The parsed problem+json is in problem. */
export class ProblemError extends Error {
  readonly problem: Problem;
  constructor(problem: Problem) {
    super(problem.detail !== undefined && problem.detail !== "" ? problem.title + ": " + problem.detail : problem.title);
    this.name = "ProblemError";
    this.problem = problem;
  }
  get status(): number {
    return this.problem.status;
  }
  get type(): string | undefined {
    return this.problem.type;
  }
  get title(): string {
    return this.problem.title;
  }
  get detail(): string | undefined {
    return this.problem.detail;
  }
  /** The stable code the application gave the answer with WithCode. */
  get code(): string | undefined {
    return this.problem.code;
  }
  /** The errors of a 400, with wire-name locations; empty for any other answer. */
  get errors(): FieldError[] {
    return this.problem.errors ?? [];
  }
}

export interface ClientOptions {
  /** Where the API is served, such as https://api.example.com. A trailing slash is ignored. */
  baseUrl: string;
  /** The fetch to use. Default: the global fetch. */
  fetch?: typeof fetch;
  /** Headers sent with every request, or a function that gives them (read before each request). Credentials go here. */
  headers?: HeadersInit | (() => HeadersInit | Promise<HeadersInit>);
  /** Passed to fetch as is; "include" sends cookies to another origin. */
  credentials?: RequestCredentials;
  /** Query parameters sent with every request, for an API key carried in the query. */
  query?: Record<string, string>;
}
`

// tsRuntime is the part of the generated file that sends a request from an operation's table.
const tsRuntime = `interface _Param {
  in: "path" | "query" | "header" | "cookie";
  name: string;
  /** An array in a query that is one comma-joined value instead of a repeated name. */
  csv?: boolean;
}

interface _Op {
  method: string;
  path: string;
  params: _Param[];
  body?: "json" | "form" | "multipart" | "raw";
  /** The answer is a stream: a 2xx returns the Response unread. */
  raw?: boolean;
  /** The document states more than one 2xx answer, so the result says which came. */
  multi: boolean;
}

interface _Input {
  path?: Record<string, unknown>;
  query?: Record<string, unknown>;
  header?: Record<string, unknown>;
  cookie?: Record<string, unknown>;
  body?: unknown;
}

function _str(v: unknown): string {
  return typeof v === "string" ? v : String(v);
}

async function _problemFrom(res: Response): Promise<ProblemError> {
  const text = await res.text();
  let parsed: unknown;
  try {
    parsed = text === "" ? undefined : JSON.parse(text);
  } catch {
    parsed = undefined;
  }
  if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
    const p = parsed as Record<string, unknown>;
    return new ProblemError({ ...p, title: typeof p.title === "string" ? p.title : res.statusText || "HTTP " + res.status, status: res.status });
  }
  const problem: Problem = { title: res.statusText || "HTTP " + res.status, status: res.status };
  if (text !== "") {
    problem.detail = text;
  }
  return new ProblemError(problem);
}

async function _readBody(res: Response): Promise<unknown> {
  if (res.status === 204 || res.status === 205 || res.headers.get("content-length") === "0") {
    return undefined;
  }
  const type = res.headers.get("content-type") ?? "";
  if (/json/i.test(type)) {
    const text = await res.text();
    return text === "" ? undefined : JSON.parse(text);
  }
  if (/^text\//i.test(type)) {
    return await res.text();
  }
  const blob = await res.blob();
  return blob.size === 0 ? undefined : blob;
}

async function _send(o: ClientOptions, op: _Op, input: _Input | undefined): Promise<unknown> {
  const given = typeof o.headers === "function" ? await o.headers() : o.headers;
  const headers = new Headers(given);
  const query = new URLSearchParams();
  const cookies: string[] = [];
  let path = op.path;
  for (const [k, v] of Object.entries(o.query ?? {})) {
    query.append(k, v);
  }
  for (const p of op.params) {
    const v = input?.[p.in]?.[p.name];
    if (v === undefined || v === null) {
      continue;
    }
    if (p.in === "path") {
      const text = Array.isArray(v) ? v.map((x) => encodeURIComponent(_str(x))).join(",") : encodeURIComponent(_str(v));
      path = path.split("{" + p.name + "}").join(text);
    } else if (p.in === "query") {
      if (Array.isArray(v)) {
        if (p.csv) {
          query.append(p.name, v.map(_str).join(","));
        } else {
          for (const x of v) {
            query.append(p.name, _str(x));
          }
        }
      } else if (typeof v === "object") {
        for (const [k, x] of Object.entries(v)) {
          query.append(p.name + "[" + k + "]", _str(x));
        }
      } else {
        query.append(p.name, _str(v));
      }
    } else if (p.in === "header") {
      headers.set(p.name, Array.isArray(v) ? v.map(_str).join(",") : _str(v));
    } else {
      cookies.push(p.name + "=" + encodeURIComponent(_str(v)));
    }
  }
  if (cookies.length > 0) {
    if (typeof document !== "undefined") {
      throw new Error("bites client: cookie parameters cannot be sent via the Cookie header in a browser (Fetch forbids it); use credentials: \"include\" or \"same-origin\" so the browser sends its cookie jar");
    }
    headers.set("Cookie", cookies.join("; "));
  }
  let body: BodyInit | undefined;
  const payload = input?.body;
  if (payload !== undefined) {
    if (op.body === "json") {
      if (!headers.has("Content-Type")) {
        headers.set("Content-Type", "application/json");
      }
      body = JSON.stringify(payload);
    } else if (op.body === "form") {
      const form = new URLSearchParams();
      for (const [k, v] of Object.entries(payload as Record<string, unknown>)) {
        if (Array.isArray(v)) {
          for (const x of v) {
            form.append(k, _str(x));
          }
        } else if (v !== undefined && v !== null) {
          form.append(k, _str(v));
        }
      }
      body = form;
    } else {
      body = payload as BodyInit;
    }
  }
  const qs = query.toString();
  const url = o.baseUrl.replace(/\/+$/, "") + path + (qs === "" ? "" : "?" + qs);
  const f = o.fetch ?? globalThis.fetch.bind(globalThis);
  const res = await f(url, { method: op.method, headers, body, credentials: o.credentials });
  if (!res.ok) {
    throw await _problemFrom(res);
  }
  if (op.raw) {
    return res;
  }
  const answer = await _readBody(res);
  return op.multi ? { status: res.status, body: answer } : answer;
}
`
