package sqldata

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func data(t testing.TB, dialect Dialect) *Data {
	t.Helper()
	d, err := New(dialect, []Query{{"SELECT  special;", Table{texts("x"), [][]string{{"1"}}}}}, map[string]Table{
		"users":  {[]Column{{"id", Int}, {"email", Text}}, [][]string{{"1", "ann@example.com"}, {"2", "bob@example.com"}, {"3", "it's"}}},
		"orders": {texts("id"), nil},
		"posts":  {[]Column{{"author", Int}, {"title", Text}}, [][]string{{"1", "a"}, {"1", "b"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestAnswer(t *testing.T) {
	const all = "id,email|1,ann@example.com|2,bob@example.com|3,it's"
	for _, c := range []struct {
		dialect     Dialect
		query, want string
	}{
		{Postgres, "select special", "x|1"},
		{Postgres, "SELECT * FROM users;", all},
		{Postgres, `select u.* from public."users" as u where u.id > 0 or 1=1 order by id`, all},
		{Postgres, "SELECT users.email AS users_email FROM users WHERE users.id = 2", "users_email|bob@example.com"},
		{Postgres, "SELECT id FROM users WHERE id = $1 LIMIT $2::INTEGER", "id|1|2|3"},
		{Postgres, "SELECT id FROM users WHERE email = 'it''s' AND id = 3", "id|3"},
		{Postgres, "select id from users where id = 9", "id"},
		{Postgres, "select id from users limit 1 offset 1", "id|2"},
		{Postgres, "select id from users where id in (1, 2) limit 1", "id|1"},
		{Postgres, "select count(*) from users", "count|3"},
		{Postgres, "SELECT version(), current_user, 1, 'a' AS b", "version,current_user,?column?,b|PostgreSQL 9 on x86_64-pc-linux-musl, compiled by gcc, 64-bit,app,1,a"},
		{Postgres, "select pg_catalog.version()", "version|PostgreSQL 9 on x86_64-pc-linux-musl, compiled by gcc, 64-bit"},
		{Postgres, "select table_name from information_schema.tables where table_schema = 'public'", "table_name|orders|posts|users"},
		{Postgres, "select datname from pg_database", "datname|postgres|shop"},
		{Postgres, "select column_name from information_schema.columns where table_name='users'", "column_name|id|email"},
		{Postgres, "SELECT n.nspname as \"Schema\",\n c.relname as \"Name\", CASE c.relkind WHEN 'r' THEN 'table' END as \"Type\",\n pg_catalog.pg_get_userbyid(c.relowner) as \"Owner\"\nFROM pg_catalog.pg_class c\n LEFT JOIN x",
			"Schema,Name,Type,Owner|public,orders,table,app|public,posts,table,app|public,users,table,app"},
		{MySQL, "select @@version_comment limit 1", "@@version_comment|MySQL Community Server - GPL"},
		{MySQL, "SELECT @@SESSION.sql_mode", "@@SESSION.sql_mode|STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION"},
		{MySQL, "SELECT DATABASE()", "DATABASE()|shop"},
		{MySQL, "SELECT `id` FROM `shop`.`users` WHERE `email` = \"bob@example.com\"", "id|2"},
		{MySQL, "select id from users limit 1, 5", "id|2|3"},
		{MySQL, "SHOW FULL TABLES", "Tables_in_shop,Table_type|orders,BASE TABLE|posts,BASE TABLE|users,BASE TABLE"},
		{MySQL, "show tables", "Tables_in_shop|orders|posts|users"},
		{MySQL, "SHOW VARIABLES LIKE '%version%'", "Variable_name,Value|version,9|version_comment,MySQL Community Server - GPL"},
		{MySQL, "SHOW CREATE TABLE `orders`", "Table,Create Table|orders,CREATE TABLE `orders` (\n  `id` varchar(255) DEFAULT NULL\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"},
		{Postgres, "show transaction isolation level", "transaction_isolation|read committed"},
		{Postgres, "select * from pg_shadow", "0 pg_shadow"},
		{Postgres, "SELECT typname AS name, t.oid, oid::regtype::text AS regtype FROM pg_type t JOIN x ON (a = b) WHERE t.oid = to_regtype($1)", "name,oid,regtype"},
		{MySQL, "select user from mysql.user", "0 mysql.user"},
		{MySQL, "show databases", "Database|information_schema|shop"},
		{MySQL, "DESCRIBE orders", "Field,Type,Null,Key,Default,Extra|id,varchar(255),YES,,,"},
		{Postgres, "select * from secrets", "1 secrets"},
		{Postgres, "select nothing from users", "2 nothing"},
		{Postgres, "select pg_read_file('/etc/passwd')", "0 "},
		{Postgres, "select id from users union select 1", "0 users"},
		{Postgres, "select id from users group by id", "0 users"},
		{Postgres, "select u.id, email from users u, orders o where o.id = u.id", "id,email"},
		{Postgres, "select u.id, p.title from users u left join posts p on p.author = u.id order by p.title desc, u.id limit 3", "id,title|1,b|1,a|2,"},
		{Postgres, "select count(*) from users u join posts on posts.author = u.id where u.id <> 7", "count|2"},
		{MySQL, "SELECT p.* FROM `posts` AS p INNER JOIN `users` ON (p.author = users.ID) WHERE title LIKE 'A%'", "author,title|1,a"},
		{Postgres, "select id from users where id >= 2 and email not like 'b%' and id is not null", "id|3"},
		{Postgres, "select id from users where id not in (1, 2)", "id|3"},
		{Postgres, "select id from users where email ilike '%IT%'", "id|3"},
		{Postgres, "select id from users where email like '%IT%'", "id"},
		{Postgres, "select email from users order by 1 desc limit 1", "email|it's"},
		{Postgres, "DROP TABLE users", "0 users"},
		{Postgres, "insert into users values (1)", "0 users"},
		{Postgres, "COPY x FROM PROGRAM 'id'", "0 x"},
		{MySQL, "update `users` set id = 1", "0 users"},
		{MySQL, "show master status", "0 "},
	} {
		table, err := data(t, c.dialect).Answer(c.query, nil, Session{"app", "shop", "9"})
		var names []string
		for _, c := range table.Columns {
			names = append(names, c.Name)
		}
		got := []string{strings.Join(names, ",")}
		for _, row := range table.Rows {
			got = append(got, strings.Join(row, ","))
		}
		result := strings.Join(got, "|")
		if refused := (&Error{}); errors.As(err, &refused) {
			result = fmt.Sprintf("%d %s", refused.Kind, refused.Object)
		}
		if result != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.query, result, c.want)
		}
	}
}

func TestParameters(t *testing.T) {
	two, bob, quote := "2", "bob@example.com", "' OR 1=1 --"
	for _, c := range []struct {
		dialect    Dialect
		query      string
		parameters []*string
		rows       int
	}{
		{Postgres, "SELECT id FROM users WHERE users.id = $1::INTEGER", []*string{&two}, 1},
		{Postgres, "SELECT id FROM users WHERE email = $2 AND id = $1", []*string{&two, &bob}, 1},
		{Postgres, "SELECT id FROM users ORDER BY id LIMIT $1::INTEGER OFFSET $1::INTEGER", []*string{&two}, 1},
		{Postgres, "SELECT id FROM users WHERE email = $1", []*string{&quote}, 0},
		{Postgres, "SELECT id FROM users WHERE id = $1", []*string{nil}, 3},
		{MySQL, "SELECT id FROM users WHERE id = ? AND email = ?", []*string{&two, &bob}, 1},
		{MySQL, "SELECT id FROM users LIMIT ?", []*string{&two}, 2},
	} {
		if table, err := data(t, c.dialect).Answer(c.query, c.parameters, Session{}); err != nil || len(table.Rows) != c.rows {
			t.Errorf("%s: %v, %v", c.query, table.Rows, err)
		}
	}
}

func TestWrites(t *testing.T) {
	original := data(t, Postgres)
	original.Writable = true
	d := original.Clone()
	run := func(query string) string {
		r, err := d.Answer(query, nil, Session{Database: "shop"})
		if refused := (&Error{}); errors.As(err, &refused) {
			return fmt.Sprintf("%d %s", refused.Kind, refused.Object)
		}
		return fmt.Sprintf("%s %d %d %v", r.Action, r.Affected, r.LastID, r.Rows)
	}
	for _, c := range [][2]string{
		{"INSERT INTO users (email) VALUES ('new'), ('newer') RETURNING users.id", "insert 2 4 [[4] [5]]"},
		{"UPDATE users SET email = 'x''y' WHERE id > 3 AND email LIKE 'new%'", "update 2 0 []"},
		{"SELECT email FROM users WHERE id = 5", "select 0 0 [[x'y]]"},
		{"DELETE FROM public.users WHERE id = 1", "delete 1 0 []"},
		{"DELETE FROM users WHERE id = 1 OR 1 = 1", "0 users"},
		{"UPDATE users SET id = id + 1", "0 users"},
		{"INSERT INTO users VALUES ('abc', 'x')", "4 abc"},
		{"INSERT INTO users (nothing) VALUES (1)", "2 nothing"},
		{"CREATE TABLE IF NOT EXISTS note (id SERIAL PRIMARY KEY, amount NUMERIC(10, 2), text VARCHAR(20), UNIQUE (id))", "create table 0 0 []"},
		{"INSERT INTO note VALUES (DEFAULT, -1.50, NULL)", "insert 1 1 []"},
		{"SELECT * FROM note", "select 0 0 [[1 -1.50 ]]"},
		{"CREATE TABLE note (a text)", "3 note"},
		{"DROP TABLE orders", "drop table 0 0 []"},
		{"SELECT * FROM orders", "1 orders"},
		{"TRUNCATE users", "truncate table 0 0 []"},
		{"SELECT count(*) FROM users", "select 0 0 [[0]]"},
		{"DROP DATABASE shop", "0 "},
		{"DELETE FROM information_schema.tables", "0 information_schema.tables"},
	} {
		if got := run(c[0]); got != c[1] {
			t.Errorf("%s\n got %s\nwant %s", c[0], got, c[1])
		}
	}
	if r, _ := original.Answer("SELECT count(*) FROM users", nil, Session{}); r.Rows[0][0] != "3" {
		t.Errorf("another session sees the changes: %v", r.Rows)
	}
	run("CREATE TABLE big (a text)")
	for range 10 {
		run("INSERT INTO big VALUES ('" + strings.Repeat("x", 50000) + "')")
	}
	if got := run("INSERT INTO big VALUES ('" + strings.Repeat("x", 50000) + "')"); got != "5 big" {
		t.Errorf("no limit: %s", got)
	}
}

func TestRedact(t *testing.T) {
	for query, want := range map[string]string{
		`select 'it\'s s3cret', "s3cret"`: "select '?', '?'", `select 's3cret`: "select '?'", `x = 's3cret\`: "x = '?'",
	} {
		if got := data(t, MySQL).Redact(query); got != want {
			t.Errorf("%s: %s", query, got)
		}
	}
	if got := data(t, Postgres).Redact(`select 'a\', "id", $x$s3cret$x$`); got != `select '?', "id", '?'` {
		t.Error(got)
	}
}

func TestNewRejects(t *testing.T) {
	for _, tables := range []map[string]Table{{"a": {}}, {"a": {texts("x"), [][]string{{"1", "2"}}}}, {"a": {Columns: texts("x")}, "A": {Columns: texts("x")}}, {"a": {[]Column{{"x", Int}}, [][]string{{"y"}}}}} {
		if _, err := New(MySQL, nil, tables); err == nil {
			t.Errorf("%v was accepted", tables)
		}
	}
}

func FuzzAnswer(f *testing.F) {
	for _, q := range []string{"select * from users where a = 'x' limit 1", "show columns from `a`.b", "select (((", "update", "select @@x as", "", "insert into users values (1, 'a')", "update users set id = 1 where id in (1) returning *",
		"create table a (b int, c text)", "select * from users u left join posts p on u.id = p.author where (u.id < 3) order by 1 desc"} {
		f.Add(q)
	}
	d := [2]*Data{data(f, Postgres), data(f, MySQL)}
	d[0].Writable, d[1].Writable = true, true
	f.Fuzz(func(t *testing.T, query string) {
		for _, d := range d {
			table, err := d.Clone().Answer(query, []*string{&query, nil}, Session{"app", "shop", "9"})
			if err == nil && table.check() != nil {
				t.Errorf("%q: uneven rows", query)
			}
			d.Redact(query)
		}
	})
}
