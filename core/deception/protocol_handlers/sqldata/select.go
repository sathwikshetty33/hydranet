package sqldata

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const maxJoined = 100_000 // combinations of rows that a join may look at

// item is one expression between SELECT and FROM.
type item struct{ expression, alias string }

func (p *parser) items(ends ...string) ([]item, bool) {
	var items []item
	for {
		var expression strings.Builder
		var alias string
		for depth := 0; ; {
			t := p.peek()
			word := strings.ToLower(t)
			if depth == 0 && (t == "" || t == "," || slices.Contains(ends, word)) {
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

// relation is the table, or the joined tables, of a statement.
type relation struct {
	Table
	owners []string // alias or name of the table of each column
}

func newRelation(t Table, owner string) relation {
	r := relation{Table: t}
	for range t.Columns {
		r.owners = append(r.owners, owner)
	}
	return r
}

// column finds a column by a name such as id, users.id or "id".
func (r relation) column(expression string) (int, string) {
	parts := strings.Split(expression, ".")
	for i := range parts {
		parts[i] = strings.Trim(parts[i], "`\"")
	}
	name := parts[len(parts)-1]
	joined := len(r.owners) > 0 && slices.ContainsFunc(r.owners, func(o string) bool { return o != r.owners[0] })
	for i, c := range r.Columns {
		if strings.EqualFold(c.Name, name) && (!joined || len(parts) == 1 || strings.EqualFold(r.owners[i], parts[len(parts)-2])) {
			return i, name
		}
	}
	return -1, name
}

// Words that can follow a table, and so are no alias.
var afterTable = []string{"where", "order", "limit", "offset", "for", "fetch", "join", "inner", "left", "on", "group", "union", "having",
	"cross", "right", "full", "natural", "using", "set", "values", "returning"}

// table reads a table and its alias.
func (d *Data) table(p *parser, action string, s Session) (relation, string, error) {
	name, ok := p.name()
	if !ok {
		return relation{}, "", &Error{Kind: Denied, Action: action}
	}
	table, ok := d.lookup(name, s)
	if !ok {
		return relation{}, name, d.missing(name, action)
	}
	alias := name[strings.LastIndex(name, ".")+1:]
	as := p.accept("as")
	if as || !slices.Contains(afterTable, strings.ToLower(p.peek())) {
		if other, ok := p.name(); ok {
			alias = other
		} else if as {
			return relation{}, name, &Error{Kind: Denied, Object: name, Action: action}
		}
	}
	return newRelation(table, alias), name, nil
}

// join adds the rows of right for which the condition holds.
func join(left, right relation, on []condition, outer bool) (relation, bool) {
	if len(left.Rows)*len(right.Rows) > maxJoined {
		return relation{}, false
	}
	out := relation{owners: slices.Concat(left.owners, right.owners)}
	out.Columns = slices.Concat(left.Columns, right.Columns)
	for _, a := range left.Rows {
		found := false
		for _, b := range right.Rows {
			if row := slices.Concat(a, b); holds(out.Columns, on, row) {
				out.Rows, found = append(out.Rows, row), true
			}
		}
		if outer && !found {
			out.Rows = append(out.Rows, slices.Concat(a, make([]string, len(right.Columns))))
		}
	}
	return out, true
}

var count = regexp.MustCompile(`(?i)^count\([^()]*\)$`)

// selectFrom answers SELECT with columns, * or count() from a table or joined tables.
// Conditions that it does not understand are ignored.
func (d *Data) selectFrom(p *parser, s Session) (Table, error) {
	denied := &Error{Kind: Denied, Action: "select"}
	if !p.accept("distinct") {
		p.accept("all")
	}
	items, ok := p.items("from", "limit")
	if !ok {
		return Table{}, denied
	}
	if !p.accept("from") {
		return d.selectValues(p, items, s, denied)
	}
	from, name, err := d.table(p, "select", s)
	if err != nil {
		if columns, ok := d.catalogue(name, items); ok {
			return Table{Columns: columns}, nil
		}
		return Table{}, err
	}
	denied.Object = name
	for more := true; more; {
		var kind string
		switch {
		case p.accept(","), p.accept("join"):
			kind = "inner"
		case p.accept("left"):
			p.accept("outer")
			kind = "left"
		case p.accept("inner"):
			kind = "inner"
		default:
			more = false
			continue
		}
		p.accept("join")
		right, _, err := d.table(p, "select", s)
		if err != nil {
			return Table{}, err
		}
		var on []condition
		if p.accept("on") {
			both := relation{Table: Table{Columns: slices.Concat(from.Columns, right.Columns)}, owners: slices.Concat(from.owners, right.owners)}
			if on, ok = p.conditions(both); !ok {
				return Table{}, denied
			}
		}
		if from, ok = join(from, right, on, kind == "left"); !ok {
			return Table{}, denied
		}
	}
	if p.accept("where") {
		rest := p.until("order", "limit", "offset", "for", "fetch", "union", "group", "having")
		if slices.ContainsFunc(rest, func(t string) bool { return strings.EqualFold(t, "select") }) {
			return Table{}, denied
		}
		inner := &parser{tokens: rest, dialect: p.dialect}
		if conditions, ok := inner.conditions(from); ok && inner.done() {
			from.Rows = filter(from, conditions)
		}
	}
	if !p.done() && !slices.Contains([]string{"order", "limit", "offset", "for", "fetch"}, strings.ToLower(p.peek())) {
		return Table{}, denied
	}
	if len(items) == 1 && count.MatchString(items[0].expression) {
		title := "count"
		if d.dialect == MySQL {
			title = items[0].expression
		}
		if items[0].alias != "" {
			title = items[0].alias
		}
		return Table{Columns: []Column{{title, Int}}, Rows: [][]string{{strconv.Itoa(len(from.Rows))}}}, nil
	}
	columns, indexes, refused := project(from, items, "select")
	if refused != nil {
		if refused.Object == "" {
			refused.Object = name
		}
		return Table{}, refused
	}
	if p.accept("order") && p.accept("by") {
		from.Rows = p.order(from, columns, indexes)
	}
	return pick(columns, indexes, p.limit(from.Rows)), nil
}

// project finds the columns that a statement asks for.
func project(from relation, items []item, action string) (columns []Column, indexes []int, refused *Error) {
	for _, it := range items {
		if it.expression == "*" || strings.HasSuffix(it.expression, ".*") {
			owner := strings.Trim(strings.TrimSuffix(strings.TrimSuffix(it.expression, "*"), "."), "`\"")
			for i, c := range from.Columns {
				if owner == "" || strings.EqualFold(owner, from.owners[i]) {
					columns, indexes = append(columns, c), append(indexes, i)
				}
			}
			continue
		}
		i, name := from.column(it.expression)
		if i < 0 {
			if strings.ContainsAny(it.expression, "()'+-|:") {
				return nil, nil, &Error{Kind: Denied, Action: action}
			}
			return nil, nil, &Error{Kind: NoColumn, Object: name, Action: action}
		}
		if it.alias != "" {
			name = it.alias
		}
		columns, indexes = append(columns, Column{name, from.Columns[i].Type}), append(indexes, i)
	}
	if len(columns) == 0 {
		return nil, nil, &Error{Kind: Denied, Action: action}
	}
	return columns, indexes, nil
}

func pick(columns []Column, indexes []int, rows [][]string) Table {
	out := Table{Columns: columns}
	for _, row := range rows {
		cells := make([]string, len(indexes))
		for i, index := range indexes {
			cells[i] = row[index]
		}
		out.Rows = append(out.Rows, cells)
	}
	return out
}

// order sorts by columns, or by their position or alias in the result. It leaves the rows
// as they are if it does not understand an expression.
func (p *parser) order(from relation, columns []Column, indexes []int) [][]string {
	type key struct {
		index int
		down  bool
	}
	var keys []key
	for {
		index := -1
		if n, err := strconv.Atoi(p.peek()); err == nil && n > 0 && n <= len(indexes) {
			p.next()
			index = indexes[n-1]
		} else if name, ok := p.name(); ok {
			if index, _ = from.column(name); index < 0 {
				if i := slices.IndexFunc(columns, func(c Column) bool { return strings.EqualFold(c.Name, name) }); i >= 0 {
					index = indexes[i]
				}
			}
		}
		if index < 0 {
			return from.Rows
		}
		down := p.accept("desc")
		if !down {
			p.accept("asc")
		}
		keys = append(keys, key{index, down})
		if !p.accept(",") {
			break
		}
	}
	rows := slices.Clone(from.Rows)
	slices.SortStableFunc(rows, func(a, b []string) int {
		for _, k := range keys {
			if c := from.Columns[k.index].compare(a[k.index], b[k.index]); c != 0 {
				if k.down {
					return -c
				}
				return c
			}
		}
		return 0
	})
	return rows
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

// condition compares a column with values, or with another column.
type condition struct {
	column int
	sign   string // = < > <= >= <> like ilike in null, also with "not " in front
	values []string
	other  int // -1: none
}

// conditions reads comparisons joined by AND. It returns false if there is anything else.
func (p *parser) conditions(r relation) ([]condition, bool) {
	var out []condition
	for {
		open := p.accept("(")
		name, ok := p.name()
		if !ok {
			return nil, false
		}
		c := condition{other: -1}
		if c.column, _ = r.column(name); c.column < 0 {
			return nil, false
		}
		column := r.Columns[c.column]
		value := func() bool {
			v, null, ok := p.value()
			if !ok || null {
				return false
			}
			v, err := column.convert(v)
			c.values = append(c.values, v)
			return err == nil
		}
		not := p.accept("not")
		switch sign := strings.ToLower(p.next()); sign {
		case "is":
			not = p.accept("not")
			c.sign = "null"
			ok = p.accept("null")
		case "in":
			c.sign = "in"
			for ok = p.accept("(") && value(); ok && p.accept(","); {
				ok = value()
			}
			ok = ok && p.accept(")")
		case "like", "ilike":
			if c.sign = sign; p.dialect == MySQL {
				c.sign = "ilike" // it ignores upper and lower case
			}
			v, null, valid := p.value()
			c.values, ok = []string{v}, valid && !null
		case "=", "<", ">", "!":
			if c.sign = sign; !not && (p.peek() == "=" || sign == "<" && p.peek() == ">") {
				c.sign += p.next()
			}
			if c.sign == "!=" {
				c.sign = "<>"
			}
			if c.sign == "!" || not {
				return nil, false
			}
			before := p.tokens
			if !value() {
				p.tokens, c.values = before, nil
				other, named := p.name()
				c.other, _ = r.column(other)
				ok = named && c.other >= 0
			}
		default:
			return nil, false
		}
		if not {
			c.sign = "not " + c.sign
		}
		if !ok || open && !p.accept(")") {
			return nil, false
		}
		out = append(out, c)
		if !p.accept("and") {
			return out, true
		}
	}
}

func holds(columns []Column, conditions []condition, row []string) bool {
	for _, c := range conditions {
		column, value := columns[c.column], row[c.column]
		null := column.Null(value)
		sign, not := strings.CutPrefix(c.sign, "not ")
		result := false
		switch {
		case sign == "null":
			result = null
		case null || c.other >= 0 && columns[c.other].Null(row[c.other]):
			return false // a comparison with NULL never holds
		case sign == "like":
			result = like(c.values[0], value)
		case sign == "ilike":
			result = like(strings.ToLower(c.values[0]), strings.ToLower(value))
		case sign == "in":
			result = slices.ContainsFunc(c.values, func(v string) bool { return column.compare(value, v) == 0 })
		default:
			other := ""
			if c.other >= 0 {
				other = row[c.other]
			} else {
				other = c.values[0]
			}
			order := column.compare(value, other)
			result = order == 0 && strings.Contains(sign, "=") || order < 0 && strings.Contains(sign, "<") || order > 0 && strings.Contains(sign, ">")
		}
		if result == not {
			return false
		}
	}
	return true
}

func filter(r relation, conditions []condition) [][]string {
	var rows [][]string
	for _, row := range r.Rows {
		if holds(r.Columns, conditions, row) {
			rows = append(rows, row)
		}
	}
	return rows
}

func (c Column) compare(a, b string) int {
	if c.Type == Int || c.Type == Numeric {
		x, _ := strconv.ParseFloat(a, 64)
		y, _ := strconv.ParseFloat(b, 64)
		return cmp.Compare(x, y)
	}
	return strings.Compare(a, b)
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
