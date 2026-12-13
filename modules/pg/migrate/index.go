package migrate

import "strings"

// concurrentIndex reads the name and the table of a CREATE [UNIQUE] INDEX CONCURRENTLY statement:
// name as the catalog holds it, table as written, for to_regclass to resolve as the statement
// does. ok is false for any other statement, and for one that gives the index no name.
func concurrentIndex(sql string) (name, table string, ok bool) {
	next := func() string {
		var tok string
		tok, sql = token(sql)
		return tok
	}
	is := func(tok, word string) bool { return strings.EqualFold(tok, word) }
	if !is(next(), "create") {
		return "", "", false
	}
	t := next()
	if is(t, "unique") {
		t = next()
	}
	if !is(t, "index") || !is(next(), "concurrently") {
		return "", "", false
	}
	t = next()
	if is(t, "if") {
		next() // not
		next() // exists
		t = next()
	}
	if t == "" || is(t, "on") || !is(next(), "on") {
		return "", "", false
	}
	table = next()
	if is(table, "only") {
		table = next()
	}
	for {
		dot, rest := token(sql)
		if dot != "." {
			break
		}
		part, rest := token(rest)
		table, sql = table+"."+part, rest
	}
	if q, quoted := strings.CutPrefix(t, `"`); quoted {
		name = strings.ReplaceAll(strings.TrimSuffix(q, `"`), `""`, `"`)
	} else {
		name = strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + 'a' - 'A'
			}
			return r
		}, t)
	}
	return name, table, table != ""
}

// token is the first token of sql past spaces and comments, and what follows it: a word, a quoted
// name with its quotes, or one byte of punctuation; "" at the end.
func token(sql string) (tok, rest string) {
	for {
		sql = strings.TrimLeft(sql, " \t\r\n\f")
		switch {
		case strings.HasPrefix(sql, "--"):
			_, sql, _ = strings.Cut(sql, "\n")
		case strings.HasPrefix(sql, "/*"):
			depth, i := 1, 2
			for i < len(sql) && depth > 0 {
				switch {
				case strings.HasPrefix(sql[i:], "/*"):
					depth, i = depth+1, i+2
				case strings.HasPrefix(sql[i:], "*/"):
					depth, i = depth-1, i+2
				default:
					i++
				}
			}
			sql = sql[i:]
		case sql == "":
			return "", ""
		case sql[0] == '"':
			for i := 1; i < len(sql); i++ {
				if sql[i] != '"' {
					continue
				}
				if i+1 < len(sql) && sql[i+1] == '"' {
					i++
					continue
				}
				return sql[:i+1], sql[i+1:]
			}
			return sql, ""
		default:
			i := 0
			for i < len(sql) && (sql[i] == '_' || sql[i] == '$' || sql[i] >= 0x80 || sql[i] >= '0' && sql[i] <= '9' || sql[i]|0x20 >= 'a' && sql[i]|0x20 <= 'z') {
				i++
			}
			i = max(i, 1)
			return sql[:i], sql[i:]
		}
	}
}
