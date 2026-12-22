package pg

import (
	"slices"
	"strings"
)

// What Check reads of a statement's text to tell whether a column can be NULL in its result. It is
// not a parser of SQL: it finds the conditions, the tables and the select list, and where it cannot
// tell, the caller refuses nothing.

// sqlToken is a word, a quoted name, a literal or one byte of punctuation of a statement, with the
// comments dropped.
type sqlToken struct {
	text string // a word in lower case, a quoted name as written without its quotes, the byte of a mark
	kind byte   // 'w' word, 'q' quoted name, 'l' literal or placeholder, 'm' mark
}

func (t sqlToken) name() bool         { return t.kind == 'w' || t.kind == 'q' }
func (t sqlToken) word(w string) bool { return t.kind == 'w' && t.text == w }
func (t sqlToken) mark(m string) bool { return t.kind == 'm' && t.text == m }
func (t sqlToken) oneOf(w ...string) bool {
	return t.kind == 'w' && slices.Contains(w, t.text)
}

// lexSQL splits sql as readSQL walks it.
func lexSQL(sql string) []sqlToken {
	var out []sqlToken
	n := len(sql)
	add := func(kind byte, text string) { out = append(out, sqlToken{text, kind}) }
	for i := 0; i < n; {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f':
			i++
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			depth := 0
			for i+1 < n {
				if sql[i] == '/' && sql[i+1] == '*' {
					depth, i = depth+1, i+2
				} else if sql[i] == '*' && sql[i+1] == '/' {
					depth, i = depth-1, i+2
					if depth == 0 {
						break
					}
				} else {
					i++
				}
			}
			if depth > 0 {
				i = n
			}
		case c == '\'' || c == '"':
			escapes := c == '\'' && len(out) > 0 && out[len(out)-1].word("e") && i > 0 && (sql[i-1] == 'e' || sql[i-1] == 'E')
			if escapes {
				out = out[:len(out)-1]
			}
			var b strings.Builder
			for i++; i < n; i++ {
				if escapes && sql[i] == '\\' {
					i++
					continue
				}
				if sql[i] == c {
					if i+1 < n && sql[i+1] == c {
						i++
					} else {
						i++
						break
					}
				}
				b.WriteByte(sql[i])
			}
			if c == '"' {
				add('q', b.String())
			} else {
				add('l', "'")
			}
		case c == '$':
			j := i + 1
			for j < n && sql[j] != '$' && isWordByte(sql[j]) {
				j++
			}
			if j < n && sql[j] == '$' && (i+1 == j || isWordStart(sql[i+1])) {
				tag := sql[i : j+1]
				if end := strings.Index(sql[j+1:], tag); end >= 0 {
					j += 1 + end + len(tag)
				} else {
					j = n
				}
			}
			add('l', "$")
			i = j
		case c >= '0' && c <= '9':
			for i < n && (isWordByte(sql[i]) || sql[i] == '.') {
				i++
			}
			add('l', "0")
		case isWordStart(c):
			j := i
			for j < n && isWordByte(sql[j]) {
				j++
			}
			add('w', strings.ToLower(sql[i:j]))
			i = j
		default:
			add('m', sql[i:i+1])
			i++
		}
	}
	return out
}

// statementText is a statement's tokens with what Check reads of them.
type statementText struct {
	toks  []sqlToken
	depth []int // the parentheses around each token; a parenthesis counts those around it
	match []int // for a "(", the index of its ")"; else the index itself
	// tables are the tables the statement names, by the name a column is qualified with: the alias,
	// or the table's own name. A CTE, a subquery and a function are not among them.
	tables map[string]string
	// wrapped says the statement reads a subquery, a CTE or a function, so a condition may name a
	// column by the name an inner select list gave it.
	wrapped bool
}

// notAlias are the words that end a table's name in a FROM list rather than rename it.
var notAlias = []string{"where", "join", "on", "using", "left", "right", "full", "inner", "cross", "outer", "natural", "group", "order", "limit", "offset", "having", "union", "intersect", "except", "set", "values", "select", "returning", "for", "window", "fetch", "do", "default", "overriding"}

func parseStatement(sql string) *statementText {
	s := &statementText{toks: lexSQL(sql), tables: map[string]string{}}
	s.depth, s.match = make([]int, len(s.toks)), make([]int, len(s.toks))
	var open []int
	for i, t := range s.toks {
		s.match[i] = i
		if t.mark(")") && len(open) > 0 {
			s.match[open[len(open)-1]] = i
			open = open[:len(open)-1]
		}
		s.depth[i] = len(open)
		if t.mark("(") {
			s.match[i] = len(s.toks) - 1
			open = append(open, i)
		}
	}
	ctes := map[string]bool{}
	for i := range s.toks {
		if !s.at(i+1).word("as") || !(s.at(i+2).mark("(") || s.at(i+2).oneOf("materialized", "not")) {
			continue
		}
		j := i
		if s.toks[i].mark(")") { // name (columns) AS (
			for j > 0 && !(s.toks[j].mark("(") && s.match[j] == i) {
				j--
			}
			j--
		}
		if j >= 0 && s.toks[j].name() {
			ctes[s.toks[j].text] = true
		}
	}
	for i, t := range s.toks {
		if !t.oneOf("from", "join", "update", "into", "using") || s.notATableList(i) {
			continue
		}
		for j := i + 1; ; j++ {
			if s.at(j).oneOf("only", "lateral") {
				j++
			}
			if s.at(j).mark("(") {
				if t.word("using") {
					break // a join's column list
				}
				s.wrapped = true
				j = s.match[j] + 1
			} else {
				if !s.at(j).name() {
					break
				}
				for s.at(j+1).mark(".") && s.at(j+2).name() {
					j += 2
				}
				table := s.toks[j].text
				j++
				if s.at(j).mark("(") && !t.word("into") {
					s.wrapped = true
					j = s.match[j] + 1
					table = ""
				}
				if s.at(j).word("as") {
					j++
				}
				alias := table
				if a := s.at(j); a.name() && !a.oneOf(notAlias...) {
					alias = a.text
					j++
				}
				switch {
				case ctes[table]:
					s.wrapped = true
				case table != "" && alias != "":
					s.tables[alias] = table
				}
			}
			// A subquery's or a function's alias and column names, before the next of the list.
			for s.at(j).name() && !s.at(j).oneOf(notAlias...) || s.at(j).word("as") {
				j++
			}
			if s.at(j).mark("(") {
				j = s.match[j] + 1
			}
			if !s.at(j).mark(",") || !t.oneOf("from", "using") {
				break
			}
		}
	}
	return s
}

// notATableList says whether the word at i only looks like the start of a list of tables: IS
// DISTINCT FROM, the FROM of EXTRACT, TRIM, SUBSTRING and OVERLAY, FOR UPDATE and DO UPDATE.
func (s *statementText) notATableList(i int) bool {
	switch s.toks[i].text {
	case "update":
		return s.at(i-1).oneOf("for", "key", "do")
	case "from":
		if s.at(i - 1).word("distinct") {
			return true
		}
		for j := i - 1; j >= 0; j-- {
			if s.depth[j] == s.depth[i]-1 && s.toks[j].mark("(") {
				return s.at(j-1).oneOf("extract", "trim", "substring", "overlay")
			}
		}
	}
	return false
}

// at is the token at i, or the zero token past either end.
func (s *statementText) at(i int) sqlToken {
	if i < 0 || i >= len(s.toks) {
		return sqlToken{}
	}
	return s.toks[i]
}

// clauseEnd is where the clause that starts at i ends: at a word that begins another clause at its
// depth, at the parenthesis that closes around it, or at the end.
func (s *statementText) clauseEnd(i, depth int) int {
	for ; i < len(s.toks) && s.depth[i] >= depth; i++ {
		t := s.toks[i]
		if s.depth[i] > depth {
			continue
		}
		if t.mark(";") || t.oneOf("group", "order", "limit", "offset", "fetch", "union", "intersect", "except", "window", "for", "returning", "where", "having", "join", "inner", "cross", "natural", "on", "set", "do") {
			break
		}
		if t.oneOf("left", "right", "full") && !s.at(i+1).mark("(") {
			break
		}
	}
	return i
}

// columnRef is one column of a result that comes from a table.
type columnRef struct {
	column  string // the table's column
	result  string // the name the result gives it
	table   string // the table's name
	source  string // the qualifier the select list reads it with; "" when it cannot be told
	visible bool   // a condition may name the column by result
}

// names says whether the token at i is the column.
func (s *statementText) names(i int, c columnRef) bool {
	t := s.toks[i]
	if !t.name() || s.at(i+1).mark("(") || s.at(i+1).mark(".") {
		return false
	}
	qualified := s.at(i-1).mark(".") && s.at(i-2).name()
	if t.text != c.column && !(t.text == c.result && (c.visible || s.wrapped)) {
		return false
	}
	if !qualified {
		return true
	}
	q := s.toks[i-2].text
	table, known := s.tables[q]
	if !known {
		return true
	}
	_, sourceKnown := s.tables[c.source]
	return table == c.table && (!sourceKnown || q == c.source)
}

// split cuts [lo, hi) at every word w at the depth of lo that is not the AND of a BETWEEN or
// inside a CASE.
func (s *statementText) split(lo, hi int, w string) [][2]int {
	var parts [][2]int
	from, cases, between := lo, 0, false
	for i := lo; i < hi; i++ {
		if s.depth[i] != s.depth[lo] {
			continue
		}
		switch t := s.toks[i]; {
		case t.word("case"):
			cases++
		case t.word("end"):
			cases--
		case cases > 0:
		case t.word("between"):
			between = true
		case t.word("and") && between:
			between = false
		case t.word(w):
			parts = append(parts, [2]int{from, i})
			from = i + 1
		}
	}
	return append(parts, [2]int{from, hi})
}

// mayExclude says whether the condition [lo, hi) may keep the rows where c is NULL out: false only
// when it surely does not.
func (s *statementText) mayExclude(lo, hi int, c columnRef) bool {
	if lo >= hi {
		return false
	}
	if parts := s.split(lo, hi, "or"); len(parts) > 1 {
		return !slices.ContainsFunc(parts, func(p [2]int) bool { return !s.mayExclude(p[0], p[1], c) })
	}
	if parts := s.split(lo, hi, "and"); len(parts) > 1 {
		return slices.ContainsFunc(parts, func(p [2]int) bool { return s.mayExclude(p[0], p[1], c) })
	}
	if s.toks[lo].mark("(") && s.match[lo] == hi-1 && !s.at(lo+1).oneOf("select", "with") {
		return s.mayExclude(lo+1, hi-1, c)
	}
	for i := lo; i < hi; i++ {
		if s.names(i, c) && !s.keepsNull(i+1) {
			return true
		}
	}
	return false
}

// keepsNull says whether what follows a column, at i, is true of a NULL: IS NULL, ISNULL, IS
// [NOT] DISTINCT FROM and the like.
func (s *statementText) keepsNull(i int) bool {
	for s.at(i).mark(":") && s.at(i+1).mark(":") { // a cast
		for i += 2; s.at(i).name() && !s.at(i).oneOf("is", "isnull", "and", "or"); i++ {
		}
	}
	switch {
	case s.at(i).word("isnull"):
		return true
	case !s.at(i).word("is"):
		return false
	case s.at(i+1).oneOf("null", "distinct", "unknown"):
		return true
	}
	return s.at(i+1).word("not") && s.at(i+2).oneOf("distinct", "true", "false")
}

// outerJoin says whether the ON or USING at i belongs to a LEFT, RIGHT or FULL join, whose
// condition keeps no row of the result out.
func (s *statementText) outerJoin(i int) bool {
	for j := i - 1; j >= 0; j-- {
		if s.depth[j] == s.depth[i] && s.toks[j].word("join") {
			return s.at(j-1).oneOf("left", "right", "full", "outer")
		}
	}
	return false
}

// excludesNull says whether any condition of the statement, at any depth, may have kept the rows
// where c is NULL out: a WHERE, a HAVING, or the ON and USING of an inner join. An outer join's
// condition and an aggregate's FILTER keep no row out.
func (s *statementText) excludesNull(c columnRef) bool {
	for i, t := range s.toks {
		switch {
		case t.word("where") && !(s.at(i-1).mark("(") && s.at(i-2).word("filter")),
			t.word("having"),
			t.word("on") && !s.at(i+1).word("conflict") && !s.at(i-1).word("distinct") && !s.outerJoin(i):
			if s.mayExclude(i+1, s.clauseEnd(i+1, s.depth[i]), c) {
				return true
			}
		case t.word("using") && s.at(i+1).mark("(") && !s.outerJoin(i):
			for j := i + 2; j < s.match[i+1]; j++ {
				if s.toks[j].name() && s.toks[j].text == c.column {
					return true
				}
			}
		case t.word("natural") && !s.at(i+1).oneOf("left", "right", "full"):
			return true
		}
	}
	return false
}

// saysNotNull says whether the outer WHERE holds "column IS NOT NULL" as a condition of its own,
// with no OR beside it: what a Feed's order is held to, where a row with NULL is lost in silence.
func (s *statementText) saysNotNull(c columnRef) bool {
	for i, t := range s.toks {
		if s.depth[i] != 0 || !t.word("where") {
			continue
		}
		lo, hi := i+1, s.clauseEnd(i+1, 0)
		if lo >= hi || len(s.split(lo, hi, "or")) > 1 {
			return false
		}
		for j := lo; j < hi; j++ {
			if s.depth[j] == 0 && s.names(j, c) && s.at(j+1).word("is") && s.at(j+2).word("not") && s.at(j+3).word("null") {
				return true
			}
		}
		return false
	}
	return false
}

// writesColumn says whether the statement gives the column a value: a SET of it, or an INSERT that
// names it or names no column. What its RETURNING answers for it is then the value given.
func (s *statementText) writesColumn(column string) bool {
	for i, t := range s.toks {
		switch {
		case t.word("set"):
			for j := i + 1; j < len(s.toks) && s.depth[j] >= s.depth[i]; j++ {
				if s.depth[j] == s.depth[i] && s.toks[j].oneOf("where", "from", "returning") {
					break
				}
				if s.depth[j] != s.depth[i] {
					continue
				}
				before := s.at(j - 1)
				if s.toks[j].name() && s.toks[j].text == column && (before.word("set") || before.mark(",")) && s.at(j+1).mark("=") {
					return true
				}
				if s.toks[j].mark("(") && (before.word("set") || before.mark(",")) && s.at(s.match[j]+1).mark("=") {
					for k := j + 1; k < s.match[j]; k++ {
						if s.toks[k].name() && s.toks[k].text == column {
							return true
						}
					}
				}
			}
		case t.word("insert") && s.at(i+1).word("into"):
			j := i + 2
			for s.at(j+1).mark(".") && s.at(j+2).name() {
				j += 2
			}
			j++
			if s.at(j).word("as") {
				j += 2
			}
			if !s.at(j).mark("(") || s.at(j+1).oneOf("select", "with") {
				if !s.at(j).word("default") {
					return true
				}
				continue
			}
			for k := j + 1; k < s.match[j]; k++ {
				if s.toks[k].name() && s.toks[k].text == column {
					return true
				}
			}
		}
	}
	return false
}

// selectItem is one item of a select list, [lo, hi), and the name its column has.
type selectItem struct {
	lo, hi, depth int
	name          string
}

// selectItems are the items of every select list of the statement, outer and inner.
func (s *statementText) selectItems() []selectItem {
	var out []selectItem
	for i, t := range s.toks {
		if !t.word("select") {
			continue
		}
		d, j := s.depth[i], i+1
		if s.at(j).word("distinct") && s.at(j+1).word("on") && s.at(j+2).mark("(") {
			j = s.match[j+2] + 1
		}
		for s.at(j).oneOf("all", "distinct") {
			j++
		}
		from := j
		end := func() {
			if j > from {
				out = append(out, selectItem{from, j, d, s.itemName(from, j)})
			}
		}
		for ; j < len(s.toks) && s.depth[j] >= d; j++ {
			if s.depth[j] > d {
				continue
			}
			t := s.toks[j]
			if t.mark(",") {
				end()
				from = j + 1
				continue
			}
			if t.word("from") && !s.at(j-1).word("distinct") || t.mark(";") || t.oneOf("where", "group", "having", "order", "limit", "offset", "fetch", "union", "intersect", "except", "window", "for") {
				break
			}
		}
		end()
	}
	return out
}

// notImplicitName are the words that end an expression and name no column.
var notImplicitName = []string{"end", "null", "true", "false", "unknown"}

// itemName is the name Postgres and SQLite give the column of the item [lo, hi): its alias, the
// column it reads, or the function it calls; "" when that cannot be told.
func (s *statementText) itemName(lo, hi int) string {
	last := s.toks[hi-1]
	if hi-lo >= 2 && last.name() {
		prev := s.toks[hi-2]
		if prev.word("as") || (prev.name() || prev.mark(")") || prev.kind == 'l') && !last.oneOf(notImplicitName...) {
			return last.text
		}
	}
	for hi-lo >= 4 && s.toks[hi-3].mark(":") && s.toks[hi-2].mark(":") {
		hi -= 3
	}
	if _, name, ok := s.columnPath(lo, hi); ok {
		return name
	}
	if s.toks[lo].name() && s.at(lo+1).mark("(") && s.match[lo+1] == hi-1 {
		return s.toks[lo].text
	}
	return ""
}

// columnPath reads [lo, hi) as a column, name or qualifier.name.
func (s *statementText) columnPath(lo, hi int) (qualifier, name string, ok bool) {
	for i := lo; i < hi; i++ {
		if (i-lo)%2 == 0 && !s.toks[i].name() || (i-lo)%2 == 1 && !s.toks[i].mark(".") {
			return "", "", false
		}
	}
	if (hi-lo)%2 != 1 || s.toks[lo].oneOf("null", "true", "false") {
		return "", "", false
	}
	if hi-lo >= 3 {
		qualifier = s.toks[hi-3].text
	}
	return qualifier, s.toks[hi-1].text, true
}

// expression is the item without its alias.
func (s *statementText) expression(it selectItem) (lo, hi int) {
	lo, hi = it.lo, it.hi
	if hi-lo >= 2 && s.toks[hi-1].name() && s.toks[hi-1].text == it.name {
		prev := s.toks[hi-2]
		if prev.word("as") {
			return lo, hi - 2
		}
		if prev.name() || prev.mark(")") || prev.kind == 'l' {
			return lo, hi - 1
		}
	}
	return lo, hi
}

// sourceOf is the qualifier the outer select list reads the result column with: "c" for c.at, or
// "" when the list does not say.
func (s *statementText) sourceOf(result string) string {
	for _, it := range s.selectItems() {
		if it.depth != 0 || it.name != result {
			continue
		}
		lo, hi := s.expression(it)
		q, _, _ := s.columnPath(lo, hi)
		return q
	}
	return ""
}

// compound says whether the statement is a UNION, INTERSECT or EXCEPT of selects.
func (s *statementText) compound() bool {
	for i, t := range s.toks {
		if s.depth[i] == 0 && t.oneOf("union", "intersect", "except") {
			return true
		}
	}
	return false
}

// nullableExpression says whether the column named name is an expression of some select list that
// may be NULL: one that is not a column, not a literal, and holds no coalesce(), count() or
// exists().
func (s *statementText) nullableExpression(name string) bool {
	for _, it := range s.selectItems() {
		if it.name != name {
			continue
		}
		lo, hi := s.expression(it)
		if _, _, column := s.columnPath(lo, hi); column {
			continue
		}
		if s.toks[lo].kind == 'l' && (hi-lo == 1 || s.at(lo+1).mark(":")) || s.toks[lo].oneOf("true", "false") && hi-lo == 1 {
			continue
		}
		safe := false
		for i := lo; i < hi; i++ {
			safe = safe || s.toks[i].oneOf("coalesce", "count", "exists") && s.at(i+1).mark("(")
		}
		if !safe {
			return true
		}
	}
	return false
}
