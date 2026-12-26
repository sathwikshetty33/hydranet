// Package sqldata answers SQL queries from made-up tables, for the database handlers. It
// understands simple SELECTs, also on joined tables, the usual questions about the server
// and, if the data is writable, simple changes. Every other statement is refused, as if the
// role had no right to it.
package sqldata

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Dialect is the kind of server that is imitated.
type Dialect int

const (
	Postgres Dialect = iota
	MySQL
)

// Table holds the made-up rows of a table.
type Table struct {
	Columns []Column   `json:"columns"`
	Rows    [][]string `json:"rows"`
}

// Query is the answer to one exact query. Upper and lower case, spacing and a final
// semicolon do not matter.
type Query struct {
	Query string `json:"query"`
	Table
}

// Session holds what a query can ask about the connection.
type Session struct{ User, Database, Version string }

// Kind says why a query fails.
type Kind int

const (
	Denied Kind = iota
	NoTable
	NoColumn
	Exists   // the table to create
	BadValue // for the type of its column
	Full     // the session wrote too much
)

// Error is a refused query. Object is the table or column, Action the first word.
type Error struct {
	Kind           Kind
	Object, Action string
	Type           Type // for BadValue
}

func (e *Error) Error() string { return fmt.Sprintf("%s refused: %s", e.Action, e.Object) }

// Result is the answer to a statement. Action is its kind, such as select or insert; the
// table is empty for changes without RETURNING.
type Result struct {
	Table
	Action   string
	Affected int
	LastID   int // the first new number of an INSERT
}

// Data is the content of a made-up database.
type Data struct {
	Writable bool // refuse changes if false; the handler gives every session a Clone

	stored  int // bytes that the session wrote
	dialect Dialect
	queries map[string]Table
	tables  map[string]Table
}

func New(dialect Dialect, queries []Query, tables map[string]Table) (*Data, error) {
	d := &Data{dialect: dialect, queries: make(map[string]Table), tables: make(map[string]Table)}
	for _, q := range queries {
		key := Normalize(q.Query)
		if _, ok := d.queries[key]; ok || key == "" {
			return nil, fmt.Errorf("query %q is empty or listed twice", q.Query)
		}
		if err := q.check(); err != nil {
			return nil, fmt.Errorf("query %q: %w", q.Query, err)
		}
		d.queries[key] = q.Table
	}
	for name, t := range tables {
		key := strings.ToLower(name)
		if _, ok := d.tables[key]; ok || key == "" || len(t.Columns) == 0 {
			return nil, fmt.Errorf("table %q has no name or columns, or is listed twice", name)
		}
		if err := t.check(); err != nil {
			return nil, fmt.Errorf("table %q: %w", name, err)
		}
		d.tables[key] = t
	}
	return d, nil
}

func (t Table) check() error {
	for _, row := range t.Rows {
		if len(row) != len(t.Columns) {
			return fmt.Errorf("a row does not have %d values", len(t.Columns))
		}
		for i, value := range row {
			if err := t.Columns[i].check(value); err != nil {
				return fmt.Errorf("column %s: %w", t.Columns[i].Name, err)
			}
		}
	}
	return nil
}

// Normalize makes two spellings of a query equal.
func Normalize(query string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.TrimRight(strings.TrimSpace(query), "; ")), " "))
}

var literals = map[Dialect]*regexp.Regexp{
	Postgres: regexp.MustCompile(`'(?:[^']|'')*'?|\$\w*\$[\s\S]*`),
	MySQL:    regexp.MustCompile(`'(?:[^'\\]|''|\\[\s\S])*(?:'|$|\\$)|"(?:[^"\\]|""|\\[\s\S])*(?:"|$|\\$)`),
}

// Redact replaces the string literals of a query: they can hold passwords and data.
func (d *Data) Redact(query string) string {
	return literals[d.dialect].ReplaceAllString(strings.Join(strings.Fields(query), " "), "'?'")
}

// Answer finds the rows of a query, or returns an *Error. The parameters replace $1 or ? of
// a prepared statement; nil is a value that the handler cannot read. A statement that
// changes the data does so even if it fails, so handlers run it on a Clone.
func (d *Data) Answer(query string, parameters []*string, s Session) (Result, error) {
	if t, ok := d.queries[Normalize(query)]; ok {
		return Result{Table: t, Action: "select"}, nil
	}
	p := &parser{tokens: tokens[d.dialect].FindAllString(query, -1), dialect: d.dialect}
	p.fill(parameters)
	for len(p.tokens) > 0 && p.tokens[len(p.tokens)-1] == ";" {
		p.tokens = p.tokens[:len(p.tokens)-1]
	}
	action := strings.ToLower(p.next())
	if slices.Contains([]string{"insert", "replace", "update", "delete", "create", "drop", "truncate"}, action) {
		if d.Writable {
			before := p.tokens
			if result, err, ok := d.write(p, action, s); ok {
				return result, err
			}
			p.tokens = before
		}
		return Result{}, refuse(p, action)
	}
	table, err := d.read(p, action, query, s)
	return Result{Table: table, Action: "select"}, err
}

func (d *Data) read(p *parser, action, query string, s Session) (Table, error) {
	switch {
	case action == "select":
		if t, ok := d.psqlList(query, s); ok {
			return t, nil
		}
		return d.selectFrom(p, s)
	case d.dialect == MySQL && slices.Contains([]string{"show", "describe", "desc", "explain"}, action):
		return d.show(p, action, s)
	case action == "show":
		name := strings.ToLower(strings.Join(p.tokens, " "))
		if value, ok := postgresSettings(s)[name]; ok {
			return Table{Columns: texts(strings.ReplaceAll(strings.TrimSuffix(name, " level"), " ", "_")), Rows: [][]string{{value}}}, nil
		}
		return Table{}, &Error{Kind: Denied, Action: action}
	}
	return Table{}, refuse(p, action)
}

// refuse finds the table of INSERT INTO t, DELETE FROM t, UPDATE t, DROP TABLE t and so on.
func refuse(p *parser, action string) *Error {
	refused := &Error{Kind: Denied, Action: action}
	if action == "create" || action == "drop" && !strings.EqualFold(p.peek(), "table") {
		return refused
	}
	for !p.done() {
		if p.accept("into") || p.accept("from") || p.accept("table") || p.accept("only") {
			continue
		}
		if name, ok := p.name(); ok {
			refused.Object = name
		}
		break
	}
	return refused
}

func postgresSettings(s Session) map[string]string {
	return map[string]string{
		"server_version": s.Version, "server_encoding": "UTF8", "client_encoding": "UTF8", "standard_conforming_strings": "on",
		"transaction isolation level": "read committed", "search_path": `"$user", public`, "timezone": "UTC", "max_connections": "100",
		"is_superuser": "off", "ssl": "off", "datestyle": "ISO, MDY", "default_transaction_read_only": "off",
	}
}

// mysqlSettings are read with @@name and SHOW VARIABLES.
func mysqlSettings(s Session) map[string]string {
	comment := "MySQL Community Server - GPL"
	if strings.Contains(s.Version, "MariaDB") {
		comment = "mariadb.org binary distribution"
	}
	return map[string]string{
		"version": s.Version, "version_comment": comment, "hostname": "db-0", "datadir": "/var/lib/mysql/", "autocommit": "1",
		"sql_mode": "STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION", "max_allowed_packet": "16777216", "secure_file_priv": "",
		"tx_isolation": "REPEATABLE-READ", "transaction_isolation": "REPEATABLE-READ", "lower_case_table_names": "0",
		"character_set_server": "utf8mb4", "character_set_client": "utf8mb4", "collation_server": "utf8mb4_uca1400_ai_ci",
	}
}

func (d *Data) typeName(t Type) string {
	if d.dialect == MySQL {
		return [...]string{"varchar(255)", "int(11)", "decimal(10,2)", "datetime", "tinyint(1)"}[t]
	}
	return [...]string{"text", "integer", "numeric", "timestamp without time zone", "boolean"}[t]
}

// missing says why a table cannot be read. The server's own tables exist, but are closed.
func (d *Data) missing(name, action string) *Error {
	schema, _, _ := strings.Cut(strings.ToLower(name), ".")
	if strings.HasPrefix(schema, "pg_") && d.dialect == Postgres ||
		slices.Contains([]string{"information_schema", "mysql", "performance_schema", "sys"}, schema) && schema != strings.ToLower(name) {
		return &Error{Kind: Denied, Object: name, Action: action}
	}
	return &Error{Kind: NoTable, Object: name, Action: action}
}

// lookup finds a table, including those that describe the database itself.
func (d *Data) lookup(name string, s Session) (Table, bool) {
	name = strings.ToLower(name)
	schema := "public"
	if d.dialect == MySQL {
		schema = s.Database
	}
	if t, ok := d.tables[strings.TrimPrefix(name, strings.ToLower(schema)+".")]; ok {
		return t, true
	}
	names := slices.Sorted(maps.Keys(d.tables))
	list := func(columns []Column, row func(table string) []string) Table {
		t := Table{Columns: columns}
		for _, n := range names {
			t.Rows = append(t.Rows, row(n))
		}
		return t
	}
	switch name {
	case "information_schema.tables":
		return list(texts("table_schema", "table_name", "table_type"), func(n string) []string { return []string{schema, n, "BASE TABLE"} }), true
	case "information_schema.columns":
		t := Table{Columns: texts("table_schema", "table_name", "column_name", "data_type")}
		for _, n := range names {
			for _, c := range d.tables[n].Columns {
				t.Rows = append(t.Rows, []string{schema, n, c.Name, strings.Split(d.typeName(c.Type), "(")[0]})
			}
		}
		return t, true
	case "information_schema.schemata":
		return Table{Columns: texts("schema_name"), Rows: [][]string{{"information_schema"}, {schema}}}, true
	}
	if d.dialect == Postgres {
		switch strings.TrimPrefix(name, "pg_catalog.") {
		case "pg_tables":
			return list(texts("schemaname", "tablename", "tableowner"), func(n string) []string { return []string{schema, n, s.User} }), true
		case "pg_database":
			return Table{Columns: texts("datname"), Rows: [][]string{{"postgres"}, {s.Database}}}, true
		case "pg_user":
			return Table{Columns: texts("usename", "usesuper"), Rows: [][]string{{s.User, "f"}}}, true
		case "pg_roles":
			return Table{Columns: texts("rolname", "rolsuper"), Rows: [][]string{{s.User, "f"}}}, true
		}
	}
	return Table{}, false
}

var psqlColumn = regexp.MustCompile(`(?i) as "([^"]+)"`)

// psqlList answers \dt, \d and \l of psql. Their queries differ between versions, but
// name the same columns.
func (d *Data) psqlList(query string, s Session) (Table, bool) {
	if d.dialect != Postgres {
		return Table{}, false
	}
	text := Normalize(query)
	var t Table
	var names []string
	for _, m := range psqlColumn.FindAllStringSubmatch(strings.Join(strings.Fields(query), " "), -1) {
		names = append(names, m[1])
	}
	t.Columns = texts(names...)
	row := func(values map[string]string) {
		cells := make([]string, len(names))
		for i, c := range names {
			cells[i] = values[c]
		}
		t.Rows = append(t.Rows, cells)
	}
	switch {
	case len(names) == 0:
		return t, false
	case strings.Contains(text, "from pg_catalog.pg_class c") && slices.Contains(names, "Schema") && slices.Contains(names, "Type"):
		for _, n := range slices.Sorted(maps.Keys(d.tables)) {
			row(map[string]string{"Schema": "public", "Name": n, "Type": "table", "Owner": s.User})
		}
		return t, true
	case strings.Contains(text, "from pg_catalog.pg_database d") && slices.Contains(names, "Name"):
		for _, n := range []string{"postgres", s.Database} {
			row(map[string]string{"Name": n, "Owner": "postgres", "Encoding": "UTF8", "Locale Provider": "libc",
				"Collate": "en_US.utf8", "Ctype": "en_US.utf8"})
		}
		return t, true
	}
	return t, false
}

// show answers SHOW and DESCRIBE of MySQL.
func (d *Data) show(p *parser, action string, s Session) (Table, error) {
	if action == "show" {
		full := p.accept("full")
		for p.accept("global") || p.accept("session") {
		}
		what := strings.ToLower(p.next())
		switch what {
		case "databases", "schemas":
			return Table{Columns: texts("Database"), Rows: [][]string{{"information_schema"}, {s.Database}}}, nil
		case "tables":
			t := Table{Columns: texts("Tables_in_"+s.Database, "Table_type")}
			for _, n := range slices.Sorted(maps.Keys(d.tables)) {
				t.Rows = append(t.Rows, []string{n, "BASE TABLE"})
			}
			if !full {
				t.Columns = t.Columns[:1]
				for i := range t.Rows {
					t.Rows[i] = t.Rows[i][:1]
				}
			}
			return t, nil
		case "create":
			p.accept("table")
			name, _ := p.name()
			table, ok := d.lookup(name, s)
			if !ok {
				return Table{}, d.missing(name, action)
			}
			var columns []string
			for _, c := range table.Columns {
				columns = append(columns, fmt.Sprintf("  `%s` %s DEFAULT NULL", c.Name, d.typeName(c.Type)))
			}
			return Table{Columns: texts("Table", "Create Table"), Rows: [][]string{{name,
				fmt.Sprintf("CREATE TABLE `%s` (\n%s\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4", name, strings.Join(columns, ",\n"))}}}, nil
		case "columns", "fields":
			if !p.accept("from") {
				p.accept("in")
			}
		case "variables", "status":
			t := Table{Columns: texts("Variable_name", "Value")}
			pattern := "%"
			if p.accept("like") {
				pattern, _ = literal(p.next())
			}
			settings := mysqlSettings(s)
			for _, name := range slices.Sorted(maps.Keys(settings)) {
				if what == "variables" && like(strings.ToLower(pattern), name) {
					t.Rows = append(t.Rows, []string{name, settings[name]})
				}
			}
			return t, nil
		case "warnings", "errors":
			return Table{Columns: texts("Level", "Code", "Message")}, nil
		case "grants":
			rights := "SELECT"
			if d.Writable {
				rights = "ALL PRIVILEGES"
			}
			return Table{Columns: texts("Grants for " + s.User + "@%"),
				Rows: [][]string{{fmt.Sprintf("GRANT "+rights+" ON `%s`.* TO `%s`@`%%`", s.Database, s.User)}}}, nil
		default:
			return Table{}, &Error{Kind: Denied, Action: action}
		}
	}
	name, _ := p.name()
	table, ok := d.lookup(name, s)
	if !ok {
		return Table{}, d.missing(name, action)
	}
	t := Table{Columns: texts("Field", "Type", "Null", "Key", "Default", "Extra")}
	for _, c := range table.Columns {
		t.Rows = append(t.Rows, []string{c.Name, d.typeName(c.Type), "YES", "", "", ""})
	}
	return t, nil
}

// like compares with a pattern of LIKE, without the sign _ for any letter.
func like(pattern, name string) bool {
	parts := strings.Split(pattern, "%")
	if len(parts) == 1 {
		return pattern == name
	}
	if !strings.HasPrefix(name, parts[0]) {
		return false
	}
	name = name[len(parts[0]):]
	for _, part := range parts[1 : len(parts)-1] {
		_, after, ok := strings.Cut(name, part)
		if !ok {
			return false
		}
		name = after
	}
	return strings.HasSuffix(name, parts[len(parts)-1])
}

// value answers an expression that needs no table.
func (d *Data) value(expression string, s Session) (column Column, value string, ok bool) {
	var name string
	key := strings.TrimPrefix(strings.ToLower(expression), "pg_catalog.")
	if d.dialect == MySQL {
		values := map[string]string{
			"version()": s.Version, "connection_id()": "42", "database()": s.Database, "schema()": s.Database, "user()": s.User + "@%", "current_user()": s.User + "@%",
			"current_user": s.User + "@%",
		}
		if setting, found := strings.CutPrefix(key, "@@"); found {
			values = mysqlSettings(s)
			key = strings.TrimPrefix(strings.TrimPrefix(setting, "session."), "global.")
		}
		value, ok = values[key]
		name = expression
	} else {
		values := map[string]string{
			"version()":    "PostgreSQL " + s.Version + " on x86_64-pc-linux-musl, compiled by gcc, 64-bit",
			"current_user": s.User, "session_user": s.User, "user": s.User, "current_database()": s.Database, "current_schema()": "public",
			"current_schema": "public", "pg_is_in_recovery()": "f",
		}
		value, ok = values[key]
		name, _, _ = strings.Cut(key, "(")
	}
	if ok {
		return Column{Name: name}, value, true
	}
	if d.dialect == Postgres {
		name = "?column?"
	} else {
		name = strings.Trim(expression, `'"`)
	}
	for _, t := range []Type{Int, Numeric} {
		if (Column{name, t}).check(expression) == nil {
			return Column{name, t}, expression, true
		}
	}
	if value, ok := literal(expression); ok {
		return Column{Name: name}, value, true
	}
	return Column{}, "", false
}
