package pg

import (
	"strings"
)

// sqlFacts is what reading a statement's text tells before it is sent: the highest placeholder
// $n, whether it takes a row lock, and a mistake of the text that makes it unreadable.
type sqlFacts struct {
	params  int    // the highest $n outside literals, quoted names and comments
	lock    string // "FOR UPDATE" and the like, as written; "" when the statement takes none
	outer   bool   // a LEFT, RIGHT or FULL join, after which a NOT NULL column may be NULL
	sets    bool   // ROLLUP, CUBE or GROUPING SETS, whose subtotal rows hold NULL in a NOT NULL column
	problem string // an unterminated literal, quoted name, comment or dollar-quoted string
	// tail is "ORDER BY", "LIMIT", "OFFSET" or "FETCH" when the statement itself has one, outside
	// parentheses; "" when it has none.
	tail string
	// main is where the statement's own verb begins, past comments and a WITH clause; -1 when a
	// WITH clause writes too, or there is no word.
	main int
}

// readSQL walks a statement the way Postgres's lexer splits it, far enough to find placeholders and
// row locks only where they are code: never inside '...' (with ” doubled), E'...' (with
// backslash escapes), "..." names, -- and nested /* */ comments, or $tag$...$tag$ strings. A $
// that follows a letter, digit or _ is part of a name (a$1), as in Postgres.
func readSQL(sql string) sqlFacts {
	f := sqlFacts{main: -1}
	var words []string // the last few keywords, upper-cased, to find FOR UPDATE and the like
	var depth int      // of parentheses
	var first string   // the first word
	var writes bool    // a WITH clause holds a data-modifying statement
	n := len(sql)
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			depth := 0
			for {
				if i+1 >= n {
					f.problem = "a /* comment is never closed"
					return f
				}
				if sql[i] == '/' && sql[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if sql[i] == '*' && sql[i+1] == '/' {
					depth--
					i += 2
					if depth == 0 {
						break
					}
					continue
				}
				i++
			}
		case c == '\'':
			escapes := i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i < 2 || !isWordByte(sql[i-2]))
			i++
			closed := false
			for i < n {
				if escapes && sql[i] == '\\' {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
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
				f.problem = "a string literal ' is never closed"
				return f
			}
			words = words[:0]
		case c == '"':
			i++
			closed := false
			for i < n {
				if sql[i] == '"' {
					if i+1 < n && sql[i+1] == '"' {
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
				f.problem = `a quoted name " is never closed`
				return f
			}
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
				if v > f.params {
					f.params = v
				}
				i = j
				words = words[:0]
				continue
			}
			for j < n && sql[j] != '$' && isWordByte(sql[j]) {
				j++
			}
			if j < n && sql[j] == '$' {
				tag := sql[i : j+1]
				end := strings.Index(sql[j+1:], tag)
				if end < 0 {
					f.problem = "a dollar-quoted string " + tag + " is never closed"
					return f
				}
				i = j + 1 + end + len(tag)
				words = words[:0]
				continue
			}
			i++
		case isWordStart(c):
			j := i
			for j < n && isWordByte(sql[j]) {
				j++
			}
			w := strings.ToUpper(sql[i:j])
			verb := w == "INSERT" || w == "UPDATE" || w == "DELETE"
			// The four are reserved words, so outside parentheses they are clauses unless they
			// label a column (AS offset, t.limit).
			if label := (i > 0 && sql[i-1] == '.') || (len(words) > 0 && words[len(words)-1] == "AS"); depth == 0 && !label {
				switch {
				case w == "LIMIT" || w == "OFFSET" || w == "FETCH":
					f.tail = w
				case w == "BY" && len(words) > 0 && words[len(words)-1] == "ORDER" && f.tail == "":
					f.tail = "ORDER BY"
				}
			}
			switch {
			case first == "":
				first = w
				if w != "WITH" {
					f.main = i
				}
			case first != "WITH":
			case depth == 0 && f.main < 0 && (verb || w == "SELECT" || w == "MERGE") && !writes:
				f.main = i
			case depth > 0 && verb && !(len(words) > 0 && words[len(words)-1] == "FOR") && !(len(words) > 1 && words[len(words)-2] == "NO"):
				writes, f.main = true, -1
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

// lockIn reports the row lock the last keywords end with: FOR UPDATE, FOR SHARE, FOR NO KEY
// UPDATE or FOR KEY SHARE.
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
// letters, digits and _, at most 63 bytes (Postgres's NAMEDATALEN).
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

// quote writes a name Postgres reads exactly as given.
func quote(name string) string { return `"` + name + `"` }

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
