package sqldata

import (
	"slices"
	"strconv"
	"strings"
)

const maxStored = 256 << 10 // bytes that one session can write

// Clone returns a copy that can be changed on its own. The rows are shared, because a
// change replaces them.
func (d *Data) Clone() *Data {
	clone := *d
	clone.tables = make(map[string]Table, len(d.tables))
	for name, t := range d.tables {
		clone.tables[name] = t
	}
	return &clone
}

// key is the name of a table in d.tables.
func (d *Data) key(name string, s Session) string {
	schema := "public."
	if d.dialect == MySQL {
		schema = strings.ToLower(s.Database) + "."
	}
	return strings.TrimPrefix(strings.ToLower(name), schema)
}

// store counts the bytes that a session writes.
func (d *Data) store(values ...string) error {
	for _, v := range values {
		d.stored += len(v) + 16
	}
	if d.stored > maxStored {
		return &Error{Kind: Full}
	}
	return nil
}

// write changes the tables. It returns false if it does not understand the statement.
func (d *Data) write(p *parser, action string, s Session) (Result, error, bool) {
	refused := &Error{Kind: Denied, Action: action}
	if action == "create" || action == "drop" || action == "truncate" {
		if !p.accept("table") && action != "truncate" {
			return Result{}, nil, false
		}
		optional := p.accept("if")
		if optional {
			p.accept("not")
			p.accept("exists")
		}
		name, ok := p.name()
		if !ok {
			return Result{}, nil, false
		}
		key := d.key(name, s)
		table, exists := d.tables[key]
		result := Result{Action: action + " table"}
		switch {
		case action == "create" && exists && !optional:
			return result, &Error{Kind: Exists, Object: name, Action: action}, true
		case action == "create" && exists:
		case action == "create":
			columns, ok := p.definitions()
			if !ok || strings.Contains(key, ".") {
				return result, refused, true
			}
			for _, c := range columns {
				if err := d.store(c.Name); err != nil {
					return result, err, true
				}
			}
			d.tables[key] = Table{Columns: columns}
		case !exists && !optional:
			return result, d.missing(name, action), true
		case action == "drop":
			delete(d.tables, key)
		default:
			d.tables[key] = Table{Columns: table.Columns}
		}
		return result, nil, true
	}

	p.accept("ignore")
	if action == "insert" || action == "replace" {
		p.accept("into")
	} else if action == "delete" && !p.accept("from") {
		return Result{}, nil, false
	}
	p.accept("only")
	from, name, err := d.table(p, action, s)
	if err != nil {
		return Result{}, err, true
	}
	refused.Object = name
	key := d.key(name, s)
	if _, own := d.tables[key]; !own {
		return Result{}, refused, true
	}
	result := Result{Action: action}
	var changed [][]string
	switch action {
	case "insert", "replace":
		result.Action = "insert"
		if changed, result.LastID, err = d.insert(p, from); err != nil {
			break
		}
		from.Rows = slices.Concat(from.Rows, changed)
	case "update", "delete":
		changed, from.Rows, err = d.change(p, from, action)
	default:
		return Result{}, nil, false
	}
	if err != nil {
		if e, ok := err.(*Error); ok {
			e.Action = action
			if e.Object == "" {
				e.Object = name
			}
		}
		return result, err, true
	}
	result.Affected = len(changed)
	p.until("returning")
	if p.accept("returning") {
		items, ok := p.items()
		if !ok {
			return result, refused, true
		}
		columns, indexes, e := project(from, items, action)
		if e != nil {
			return result, e, true
		}
		result.Table = pick(columns, indexes, changed)
	}
	d.tables[key] = Table{Columns: from.Columns, Rows: from.Rows}
	return result, nil, true
}

// insert reads [(columns)] VALUES (...), (...). A first column of whole numbers that is
// left out counts up.
func (d *Data) insert(p *parser, from relation) (rows [][]string, lastID int, err error) {
	var into []int
	if p.accept("(") {
		for {
			name, ok := p.name()
			i, _ := from.column(name)
			if !ok || i < 0 {
				return nil, 0, &Error{Kind: NoColumn, Object: name}
			}
			into = append(into, i)
			if !p.accept(",") {
				break
			}
		}
		if !p.accept(")") {
			return nil, 0, &Error{Kind: Denied}
		}
	} else {
		for i := range from.Columns {
			into = append(into, i)
		}
	}
	if !p.accept("values") && !p.accept("value") {
		return nil, 0, &Error{Kind: Denied}
	}
	next := 1
	if from.Columns[0].Type == Int {
		for _, row := range from.Rows {
			if n, _ := strconv.Atoi(row[0]); n >= next {
				next = n + 1
			}
		}
	}
	for {
		if !p.accept("(") {
			return nil, 0, &Error{Kind: Denied}
		}
		row := make([]string, len(from.Columns))
		for i, column := range into {
			if i > 0 && !p.accept(",") {
				return nil, 0, &Error{Kind: Denied}
			}
			if row[column], err = p.valueFor(from.Columns[column]); err != nil {
				return nil, 0, err
			}
		}
		if !p.accept(")") {
			return nil, 0, &Error{Kind: Denied}
		}
		if from.Columns[0].Type == Int && row[0] == "" {
			row[0] = strconv.Itoa(next)
			if lastID == 0 {
				lastID = next
			}
			next++
		}
		if err := d.store(row...); err != nil {
			return nil, 0, err
		}
		rows = append(rows, row)
		if !p.accept(",") {
			return rows, lastID, nil
		}
	}
}

// change applies UPDATE and DELETE. Unlike SELECT it needs to understand all conditions.
func (d *Data) change(p *parser, from relation, action string) (changed, rows [][]string, err error) {
	set := make(map[int]string)
	if action == "update" {
		if !p.accept("set") {
			return nil, nil, &Error{Kind: Denied}
		}
		for {
			name, ok := p.name()
			column, _ := from.column(name)
			if !ok || column < 0 {
				return nil, nil, &Error{Kind: NoColumn, Object: name}
			}
			if !p.accept("=") {
				return nil, nil, &Error{Kind: Denied}
			}
			if set[column], err = p.valueFor(from.Columns[column]); err != nil {
				return nil, nil, err
			}
			if !p.accept(",") {
				break
			}
		}
	}
	var conditions []condition
	if p.accept("where") {
		var ok bool
		if conditions, ok = p.conditions(from); !ok {
			return nil, nil, &Error{Kind: Denied}
		}
	}
	if !p.done() && !strings.EqualFold(p.peek(), "returning") {
		return nil, nil, &Error{Kind: Denied}
	}
	for _, row := range from.Rows {
		if !holds(from.Columns, conditions, row) {
			rows = append(rows, row)
			continue
		}
		if action == "update" {
			row = slices.Clone(row)
			for column, value := range set {
				row[column] = value
				if err := d.store(value); err != nil {
					return nil, nil, err
				}
			}
			rows = append(rows, row)
		}
		changed = append(changed, row)
	}
	return changed, rows, nil
}

func (p *parser) valueFor(c Column) (string, error) {
	value, null, ok := p.value()
	if !ok {
		return "", &Error{Kind: Denied}
	}
	if null {
		return "", nil
	}
	return c.convert(value)
}

// definitions reads the columns of CREATE TABLE. Unknown types become text.
func (p *parser) definitions() ([]Column, bool) {
	if !p.accept("(") {
		return nil, false
	}
	var columns []Column
	for {
		definition := p.until(",", ")")
		one := &parser{tokens: definition, dialect: p.dialect}
		if !slices.Contains([]string{"primary", "unique", "constraint", "key", "foreign", "check", "index"}, strings.ToLower(one.peek())) {
			name, ok := one.name()
			if !ok || len(columns) >= 100 {
				return nil, false
			}
			c := Column{Name: name}
			kind := strings.ToLower(one.next())
			for _, t := range []struct {
				part string
				kind Type
			}{{"int", Int}, {"serial", Int}, {"numeric", Numeric}, {"decimal", Numeric}, {"timestamp", Timestamp}, {"datetime", Timestamp}, {"bool", Bool}} {
				if strings.Contains(kind, t.part) && kind != "point" {
					c.Type = t.kind
					break
				}
			}
			columns = append(columns, c)
		}
		if p.accept(",") {
			continue
		}
		return columns, p.accept(")") && len(columns) > 0
	}
}
