package sqlite

import (
	"strings"
)

// sqlFacts is what reading a statement's text tells before it is sent: the highest placeholder
// $n, the row lock it asks for, its verb, whether it reads json_each($1), and a mistake of the
// text that makes it unusable.
type sqlFacts struct {
	params   int    // the highest $n outside literals, quoted names and comments
	lock     string // "FOR UPDATE" and the like, as written; "" when the statement asks for none
	verb     string // the statement's verb in upper case, after a WITH clause: SELECT, INSERT, UPDATE, DELETE ...
	outer    bool   // a LEFT, RIGHT or FULL join, after which a NOT NULL column may be NULL
	sets     bool   // ROLLUP, CUBE or GROUPING SETS, whose subtotal rows hold NULL in a NOT NULL column
	jsonEach bool   // json_each($1) appears in the SQL, which is how a Keyed reads its keys
	tail     string // "ORDER BY" or "LIMIT" when the statement itself has one, outside parentheses
	problem  string // an unterminated literal, quoted name or comment, a placeholder that is not $n, a second statement
}

// mainVerbs are the words a statement's verb is found among after a WITH clause.
var mainVerbs = map[string]bool{"SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "REPLACE": true, "VALUES": true}

// readSQL walks a statement the way SQLite's tokenizer splits it, far enough to find placeholders,
// row locks and the verb only where they are code: never inside '...' (with ” doubled), "...",
// `...` and [...] names, -- and /* */ comments. A $ that follows a letter, digit or _ is part of a
// name (a$1), as in SQLite. SQLite also reads ?, ?NNN, :name, @name and $name as parameters; each
// is a problem here, since the placeholders of this package are $1, $2 ... as in modules/pg, and
// so is a second statement after a semicolon.
func readSQL(sql string) sqlFacts {
	var f sqlFacts
	var words []string // the last few keywords, upper-cased, to find FOR UPDATE and the like
	depth := 0
	first := true
	ended := false // a ; was read: only spaces and comments may follow
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		if ended && c != ' ' && c != '\t' && c != '\n' && c != '\r' && c != ';' && !(c == '-' && i+1 < n && sql[i+1] == '-') && !(c == '/' && i+1 < n && sql[i+1] == '*') {
			f.problem = "a second statement after the ; (one declaration is one statement: declare each statement on its own)"
			return f
		}
		switch {
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				f.problem = "a /* comment is never closed"
				return f
			}
			i += 2 + end + 2
		case c == '\'' || c == '"' || c == '`':
			i++
			closed := false
			for i < n {
				if sql[i] == c {
					if i+1 < n && sql[i+1] == c {
						i += 2
						continue
					}
					i++
					closed = true
					break
				}
				i++
			}
			if !closed {
				switch c {
				case '\'':
					f.problem = "a string literal ' is never closed"
				case '"':
					f.problem = `a quoted name " is never closed`
				default:
					f.problem = "a quoted name ` is never closed"
				}
				return f
			}
			words = words[:0]
		case c == '[':
			end := strings.IndexByte(sql[i+1:], ']')
			if end < 0 {
				f.problem = "a quoted name [ is never closed"
				return f
			}
			i += 1 + end + 1
			words = words[:0]
		case c == '$' && (i == 0 || !isWordByte(sql[i-1])):
			j := i + 1
			if j < n && sql[j] >= '0' && sql[j] <= '9' {
				v := 0
				for j < n && sql[j] >= '0' && sql[j] <= '9' {
					if v < 1<<20 {
						v = v*10 + int(sql[j]-'0')
					}
					j++
				}
				if v == 0 {
					f.problem = "the placeholder $0 (placeholders count from $1)"
					return f
				}
				if v > f.params {
					f.params = v
				}
				if v == 1 && inJSONEach(sql, i, j) {
					f.jsonEach = true
				}
				if j == n || !isWordByte(sql[j]) {
					i = j
					words = words[:0]
					continue
				}
				// $1foo is one name to SQLite, not $1 and a word.
			}
			f.problem = "a named placeholder " + placeholderAt(sql, i) + " (write $1, $2 ... and give the arguments in that order)"
			return f
		case c == ':' && i+1 < n && sql[i+1] == ':':
			f.problem = "a Postgres cast ::" + placeholderAt(sql, i+1)[1:] + ", which SQLite does not have (write CAST(x AS TEXT), or leave the cast out: a STRICT column holds its type)"
			return f
		case c == '?' || ((c == ':' || c == '@') && i+1 < n && isWordByte(sql[i+1])):
			f.problem = "the placeholder " + placeholderAt(sql, i) + " (write $1, $2 ..., as in modules/pg, and give the arguments in that order)"
			return f
		case isWordStart(c):
			j := i
			for j < n && isWordByte(sql[j]) {
				j++
			}
			w := strings.ToUpper(sql[i:j])
			if depth == 0 && f.verb == "" {
				if mainVerbs[w] || (first && w != "WITH") {
					f.verb = w
				}
			}
			first = false
			if label := (i > 0 && sql[i-1] == '.') || (len(words) > 0 && words[len(words)-1] == "AS"); depth == 0 && !label {
				switch {
				case w == "LIMIT":
					f.tail = "LIMIT"
				case w == "BY" && len(words) > 0 && words[len(words)-1] == "ORDER" && f.tail == "":
					f.tail = "ORDER BY"
				}
			}
			words = append(words, w)
			if len(words) > 4 {
				words = words[1:]
			}
			if f.lock == "" {
				f.lock = lockIn(words)
			}
			if k := len(words); k >= 2 && (words[k-1] == "JOIN" || words[k-1] == "OUTER") && (words[k-2] == "LEFT" || words[k-2] == "RIGHT" || words[k-2] == "FULL") {
				f.outer = true
			}
			if k := len(words); words[k-1] == "ROLLUP" || words[k-1] == "CUBE" || (k >= 2 && words[k-2] == "GROUPING" && words[k-1] == "SETS") {
				f.sets = true
			}
			i = j
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == ';':
			ended = true
			i++
		default:
			switch c {
			case '(':
				depth++
			case ')':
				depth--
			}
			words = words[:0]
			i++
		}
	}
	return f
}

// placeholderAt is the placeholder that starts at i, for a message.
func placeholderAt(sql string, i int) string {
	j := i + 1
	for j < len(sql) && (isWordByte(sql[j]) && sql[j] != '$') {
		j++
	}
	return sql[i:j]
}

// inJSONEach reports whether the $1 at sql[i:j] is the one argument of json_each: json_each($1),
// spaces allowed around it.
func inJSONEach(sql string, i, j int) bool {
	k := i - 1
	for k >= 0 && isSpace(sql[k]) {
		k--
	}
	if k < 0 || sql[k] != '(' {
		return false
	}
	k--
	for k >= 0 && isSpace(sql[k]) {
		k--
	}
	const name = "json_each"
	start := k - len(name) + 1
	if start < 0 || !strings.EqualFold(sql[start:k+1], name) || (start > 0 && isWordByte(sql[start-1])) {
		return false
	}
	for j < len(sql) && isSpace(sql[j]) {
		j++
	}
	return j < len(sql) && sql[j] == ')'
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// lockIn reports the row lock the last keywords end with: FOR UPDATE, FOR SHARE, FOR NO KEY
// UPDATE or FOR KEY SHARE, which Postgres knows and SQLite does not.
func lockIn(w []string) string {
	k := len(w)
	switch {
	case k >= 2 && w[k-2] == "FOR" && (w[k-1] == "UPDATE" || w[k-1] == "SHARE"):
		return "FOR " + w[k-1]
	case k >= 4 && w[k-4] == "FOR" && w[k-3] == "NO" && w[k-2] == "KEY" && w[k-1] == "UPDATE":
		return "FOR NO KEY UPDATE"
	case k >= 3 && w[k-3] == "FOR" && w[k-2] == "KEY" && w[k-1] == "SHARE":
		return "FOR KEY SHARE"
	}
	return ""
}

func isWordStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isWordByte(c byte) bool {
	return isWordStart(c) || (c >= '0' && c <= '9') || c == '$'
}

// isIdent reports whether s is a lower-case SQL name that needs no quoting: a letter or _, then
// letters, digits and _, at most 63 bytes, the rule modules/pg holds names to.
func isIdent(s string) bool {
	if s == "" || len(s) > 63 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '_' || (c >= 'a' && c <= 'z') || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}

// quote writes a name SQLite reads exactly as given.
func quote(name string) string { return `"` + name + `"` }

// quoteName is quote for a name read from the database, which can hold a double quote.
func quoteName(name string) string { return quote(strings.ReplaceAll(name, `"`, `""`)) }

// short is the first line of a statement, cut to 60 bytes, for an error that names it.
func short(sql string) string {
	s := strings.TrimSpace(sql)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i]) + " ..."
	}
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}

// readsOnly reports whether sql can run on a reader of the Pool: a SELECT, a VALUES, an EXPLAIN
// (which never runs what it explains), a WITH that holds no INSERT, UPDATE, DELETE or REPLACE, or
// a description of a statement, which only prepares it. Whatever it cannot tell is a write. A
// reader has query_only on, so a write it were given would be refused, never made. It allocates
// nothing, since it runs for every statement of the pool.
func readsOnly(sql string) bool {
	if strings.HasPrefix(sql, describePrefix) {
		return true
	}
	first, with, ended := true, false, false
	for i := 0; i < len(sql); {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
			continue
		case c == '-' && strings.HasPrefix(sql[i:], "--"):
			i += until(sql[i:], "\n")
			continue
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			i += 2 + until(sql[i+2:], "*/")
			continue
		}
		if ended {
			return false // a second statement
		}
		j := i
		for j < len(sql) && isWord(sql[j]) {
			j++
		}
		word := sql[i:j]
		if first {
			switch {
			case strings.EqualFold(word, "SELECT"), strings.EqualFold(word, "VALUES"), strings.EqualFold(word, "EXPLAIN"):
			case strings.EqualFold(word, "WITH"):
				with = true
			default:
				return false
			}
			first = false
			if !with && strings.IndexByte(sql[j:], ';') < 0 {
				return true // nothing to read further for: there is no second statement
			}
		} else if with && writes(word) && !strings.HasPrefix(strings.TrimLeft(sql[j:], " \t\r\n"), "(") {
			return false // replace(...) is a function
		}
		switch {
		case j > i:
			i = j
		case c == '\'' || c == '"' || c == '`':
			i += 1 + until(sql[i+1:], sql[i:i+1]) // a doubled quote is two literals side by side
		case c == '[':
			i += 1 + until(sql[i+1:], "]")
		default:
			ended = c == ';'
			i++
		}
	}
	return !first
}

func writes(word string) bool {
	return strings.EqualFold(word, "INSERT") || strings.EqualFold(word, "UPDATE") || strings.EqualFold(word, "DELETE") || strings.EqualFold(word, "REPLACE")
}

// until is how much of s runs through the first end, and all of s when there is none.
func until(s, end string) int {
	if i := strings.Index(s, end); i >= 0 {
		return i + len(end)
	}
	return len(s)
}

func isWord(c byte) bool {
	return c == '_' || c == '$' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || c >= 0x80
}
