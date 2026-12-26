package sqldata

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Words, quoted names, strings, parameters, numbers and single signs.
var tokens = map[Dialect]*regexp.Regexp{
	Postgres: regexp.MustCompile(`'(?:[^']|'')*'|"[^"]*"|\$\d+|[\pL_][\pL\pN_$]*|\d+(?:\.\d+)?|::|\S`),
	MySQL:    regexp.MustCompile("'(?:[^'\\\\]|''|\\\\[\\s\\S])*'|\"(?:[^\"\\\\]|\"\"|\\\\[\\s\\S])*\"|`[^`]*`|@@[\\w.]+|[\\pL_][\\pL\\pN_$]*|\\d+(?:\\.\\d+)?|\\S"),
}

type parser struct {
	tokens  []string
	dialect Dialect
}

// fill puts the parameters into the query. They become strings or numbers, never SQL.
func (p *parser) fill(parameters []*string) {
	position := 0
	for i, t := range p.tokens {
		n := 0
		if p.dialect == Postgres && len(t) > 1 && t[0] == '$' {
			n, _ = strconv.Atoi(t[1:])
		} else if p.dialect == MySQL && t == "?" {
			position++
			n = position
		}
		if n < 1 || n > len(parameters) || parameters[n-1] == nil {
			continue
		}
		value := *parameters[n-1]
		if _, err := strconv.Atoi(value); err != nil || value[0] < '0' {
			value = "'" + strings.ReplaceAll(value, "'", "''") + "'"
		}
		p.tokens[i] = value
	}
}

func (p *parser) done() bool { return len(p.tokens) == 0 }

func (p *parser) peek() string {
	if p.done() {
		return ""
	}
	return p.tokens[0]
}

func (p *parser) next() string {
	t := p.peek()
	if t != "" {
		p.tokens = p.tokens[1:]
	}
	return t
}

func (p *parser) accept(word string) bool {
	if !strings.EqualFold(p.peek(), word) || p.done() {
		return false
	}
	p.next()
	return true
}

// name reads a name such as users, public.users or "Users".
func (p *parser) name() (string, bool) {
	var parts []string
	for {
		t := p.peek()
		switch {
		case t != "" && (t[0] == '_' || t[0] >= 0x80 || t[0]|0x20 >= 'a' && t[0]|0x20 <= 'z'):
			if p.dialect == Postgres {
				t = strings.ToLower(t)
			}
		case len(t) > 1 && (t[0] == '`' || t[0] == '"' && p.dialect == Postgres):
			t = t[1 : len(t)-1]
		default:
			return strings.Join(parts, "."), false
		}
		p.next()
		parts = append(parts, t)
		if !p.accept(".") {
			return strings.Join(parts, "."), true
		}
	}
}

// literal reads a string or number.
func literal(t string) (string, bool) {
	if len(t) > 1 && (t[0] == '\'' || t[0] == '"') && t[len(t)-1] == t[0] {
		return strings.ReplaceAll(t[1:len(t)-1], t[:1]+t[:1], t[:1]), true
	}
	return t, t != "" && t[0] >= '0' && t[0] <= '9'
}

// item is one expression between SELECT and FROM.
type item struct{ expression, alias string }

// ends are the words after the table and its conditions.
var ends = []string{"order", "limit", "offset", "for", "fetch", ""}

func (p *parser) items() ([]item, bool) {
	var items []item
	for {
		var expression strings.Builder
		var alias string
		for depth := 0; ; {
			t := p.peek()
			word := strings.ToLower(t)
			if depth == 0 && (t == "" || t == "," || word == "from" || word == "limit") {
				break
			}
			if depth == 0 && word == "as" {
				p.next()
				t = p.next()
				if name, ok := literal(t); ok {
					alias = name
				} else {
					alias = strings.Trim(t, "`\"")
				}
				break
			}
			if t == "" {
				return nil, false
			}
			switch t {
			case "(":
				depth++
			case ")":
				depth--
			}
			expression.WriteString(p.next())
		}
		if expression.Len() == 0 {
			return nil, false
		}
		items = append(items, item{expression.String(), alias})
		if !p.accept(",") {
			return items, true
		}
	}
}

var count = regexp.MustCompile(`(?i)^count\([^()]*\)$`)

// selectFrom answers SELECT with columns, * or count() from one table. Conditions of the
// form column = value, joined by AND, are applied; all others are ignored.
func (d *Data) selectFrom(p *parser, s Session) (Table, error) {
	denied := &Error{Kind: Denied, Action: "select"}
	if !p.accept("distinct") {
		p.accept("all")
	}
	items, ok := p.items()
	if !ok {
		return Table{}, denied
	}
	if !p.accept("from") {
		return d.selectValues(p, items, s, denied)
	}
	name, ok := p.name()
	if !ok {
		return Table{}, denied
	}
	table, ok := d.lookup(name, s)
	if !ok {
		if columns, ok := d.catalogue(name, items); ok {
			return Table{Columns: columns}, nil
		}
		return Table{}, d.missing(name, "select")
	}
	denied.Object = name
	p.accept("as")
	if !p.accept("where") && !slices.Contains(ends, strings.ToLower(p.peek())) {
		if _, ok := p.name(); !ok { // an alias
			return Table{}, denied
		}
		p.accept("where")
	}
	conditions := p.until(ends)
	if slices.ContainsFunc(conditions, func(t string) bool {
		return slices.Contains([]string{"join", "union", "group", ",", "select"}, strings.ToLower(t)) && !inList(conditions, t)
	}) {
		return Table{}, denied
	}
	rows := filter(table, conditions, p.dialect)

	out := Table{}
	var from []int // index of the column of each result column
	for _, it := range items {
		expression := it.expression
		if count.MatchString(expression) && len(items) == 1 {
			title := "count"
			if d.dialect == MySQL {
				title = expression
			}
			if it.alias != "" {
				title = it.alias
			}
			return Table{Columns: []Column{{title, Int}}, Rows: [][]string{{strconv.Itoa(len(rows))}}}, nil
		}
		if expression == "*" || strings.HasSuffix(expression, ".*") {
			for i, c := range table.Columns {
				out.Columns, from = append(out.Columns, c), append(from, i)
			}
			continue
		}
		i, name := columnIndex(table, expression)
		if i < 0 {
			if strings.ContainsAny(expression, "()'+-|:") {
				return Table{}, denied
			}
			return Table{}, &Error{Kind: NoColumn, Object: name, Action: "select"}
		}
		if it.alias != "" {
			name = it.alias
		}
		out.Columns, from = append(out.Columns, Column{name, table.Columns[i].Type}), append(from, i)
	}
	for _, row := range p.limit(rows) {
		cells := make([]string, len(from))
		for i, column := range from {
			cells[i] = row[column]
		}
		out.Rows = append(out.Rows, cells)
	}
	return out, nil
}

// catalogue answers queries on the server's own tables without rows. Every user can read
// most of them, and drivers do so when they connect.
func (d *Data) catalogue(name string, items []item) ([]Column, bool) {
	name = strings.TrimPrefix(strings.ToLower(name), "pg_catalog.")
	closed := []string{"pg_shadow", "pg_authid", "pg_statistic", "pg_user_mapping", "pg_largeobject"}
	if !strings.HasPrefix(name, "information_schema.") && (d.dialect != Postgres || !strings.HasPrefix(name, "pg_") || slices.Contains(closed, name)) {
		return nil, false
	}
	var columns []Column
	for _, it := range items {
		title := it.alias
		if title == "" {
			title = strings.Trim(it.expression[strings.LastIndex(it.expression, ".")+1:], "`\"")
		}
		if title == "*" {
			return nil, false
		}
		columns = append(columns, Column{Name: title})
	}
	return columns, true
}

func (d *Data) selectValues(p *parser, items []item, s Session, denied error) (Table, error) {
	if !p.done() && !p.accept("limit") {
		return Table{}, denied
	}
	out := Table{Rows: [][]string{nil}}
	for _, it := range items {
		column, value, ok := d.value(it.expression, s)
		if !ok {
			return Table{}, denied
		}
		if it.alias != "" {
			column.Name = it.alias
		}
		out.Columns, out.Rows[0] = append(out.Columns, column), append(out.Rows[0], value)
	}
	return out, nil
}

// inList says whether every comma belongs to a list in parentheses, as in IN (1, 2).
func inList(conditions []string, t string) bool {
	depth := 0
	for _, c := range conditions {
		switch {
		case c == "(":
			depth++
		case c == ")":
			depth--
		case c == t && depth == 0:
			return false
		}
	}
	return t == ","
}

func (p *parser) until(words []string) []string {
	n := 0
	for n < len(p.tokens) && !slices.Contains(words, strings.ToLower(p.tokens[n])) {
		n++
	}
	head := p.tokens[:n]
	p.tokens = p.tokens[n:]
	return head
}

// columnIndex finds a column by a name such as id, users.id or "id".
func columnIndex(t Table, expression string) (int, string) {
	name := expression[strings.LastIndex(expression, ".")+1:]
	name = strings.Trim(name, "`\"")
	return slices.IndexFunc(t.Columns, func(c Column) bool { return strings.EqualFold(c.Name, name) }), name
}

// filter applies conditions if it understands all of them.
func filter(t Table, conditions []string, dialect Dialect) [][]string {
	rows := t.Rows
	p := &parser{tokens: conditions, dialect: dialect}
	for !p.done() {
		name, ok := p.name()
		if !ok || !p.accept("=") {
			return t.Rows
		}
		column, _ := columnIndex(t, name)
		value, ok := literal(p.next())
		if p.accept("::") {
			p.name()
		}
		if column < 0 || !ok || !p.done() && !p.accept("and") {
			return t.Rows
		}
		var kept [][]string
		for _, row := range rows {
			if row[column] == value {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	return rows
}

// limit applies LIMIT n, OFFSET n and MySQL's LIMIT offset, n.
func (p *parser) limit(rows [][]string) [][]string {
	number := func() int {
		if n, err := strconv.Atoi(p.peek()); err == nil && n >= 0 {
			p.next()
			return n
		}
		return -1
	}
	most, skip := -1, 0
	for !p.done() {
		switch {
		case p.accept("limit"):
			most = number()
			if p.accept(",") {
				skip, most = most, number()
			}
		case p.accept("offset"):
			skip = number()
		default:
			p.next()
		}
	}
	rows = rows[min(max(skip, 0), len(rows)):]
	if most >= 0 {
		rows = rows[:min(most, len(rows))]
	}
	return rows
}
