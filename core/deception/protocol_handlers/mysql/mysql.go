// Package mysql imitates a MySQL or MariaDB server with made-up tables. It supports text
// queries and prepared statements.
package mysql

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/sqldata"
)

const (
	maxPacket     = 64 << 10
	maxStatements = 100
	maxPrepared   = 256 << 10 // bytes of all statements that a session prepares

	clientConnectWithDB   = 1 << 3
	clientSSL             = 1 << 11
	clientPluginAuth      = 1 << 19
	clientLenencAuth      = 1 << 21
	clientSecure          = 1 << 15
	statusAutocommit      = 2
	statusInTransaction   = 1
	utf8mb4               = 45
	nativePassword        = "mysql_native_password"
	cachingSHA2           = "caching_sha2_password"
	serverCapabilities    = 1 | 2 | clientConnectWithDB | 1<<9 | 1<<13 | clientSecure | 1<<16 | 1<<17 | clientPluginAuth | clientLenencAuth
	defaultMariaDBVersion = "11.4.4-MariaDB-ubu2404"
)

// Settings of a mysql profile. Statements that the made-up database does not understand
// are refused, as for a user that can only read.
type Settings struct {
	Auth          string                   `json:"auth"`           // any_password (default) or reject
	Username      string                   `json:"username"`       // the only user; empty: every user exists
	Database      string                   `json:"database"`       // default app
	ServerVersion string                   `json:"server_version"` // default a MariaDB 11.4
	Tables        map[string]sqldata.Table `json:"tables"`
	Queries       []sqldata.Query          `json:"queries"` // answers to exact queries
	// Writable accepts changes of the tables. They last until the connection ends.
	Writable bool `json:"writable"`
}

type Handler struct {
	settings Settings
	data     *sqldata.Data
}

func New(raw json.RawMessage) (protocolhandler.StreamHandler, error) {
	s := Settings{Auth: "any_password", Database: "app", ServerVersion: defaultMariaDBVersion}
	if err := protocolhandler.DecodeSettings(raw, &s); err != nil {
		return nil, fmt.Errorf("mysql settings: %w", err)
	}
	if s.Auth != "any_password" && s.Auth != "reject" {
		return nil, fmt.Errorf("mysql settings: unknown auth %q", s.Auth)
	}
	data, err := sqldata.New(sqldata.MySQL, s.Queries, s.Tables)
	if err != nil {
		return nil, fmt.Errorf("mysql settings: %w", err)
	}
	data.Writable = s.Writable
	return &Handler{settings: s, data: data}, nil
}

var autocommit = regexp.MustCompile(`(?i)autocommit\s*=\s*(\w+)`)

func (h *Handler) Protocol() string { return "mysql" }

func (h *Handler) Handle(_ context.Context, session protocolhandler.StreamSession) error {
	c := &conn{
		handler: h, session: session, reader: bufio.NewReader(session.Conn), writer: bufio.NewWriter(session.Conn),
		data: h.data, committed: h.data, status: statusAutocommit, statements: make(map[uint32]string),
		sql: sqldata.Session{Database: h.settings.Database, Version: h.settings.ServerVersion},
	}
	ok, err := c.login()
	if ok && err == nil {
		err = c.serve()
	}
	if flushErr := c.writer.Flush(); err == nil {
		err = flushErr
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

type conn struct {
	handler    *Handler
	session    protocolhandler.StreamSession
	reader     *bufio.Reader
	writer     *bufio.Writer
	sequence   byte
	status     int
	sql        sqldata.Session
	data       *sqldata.Data // replaced by every change
	committed  *sqldata.Data // for ROLLBACK
	statements map[uint32]string
	prepared   int // bytes
	lastID     uint32
}

func (c *conn) login() (bool, error) {
	nonce := make([]byte, 20)
	rand.Read(nonce)
	for i := range nonce { // it must not contain a zero byte
		nonce[i] = nonce[i]%94 + 33
	}
	capabilities := serverCapabilities
	if c.session.TLS != nil {
		capabilities |= clientSSL
	}
	plugin := nativePassword
	if !strings.Contains(c.sql.Version, "MariaDB") {
		plugin = cachingSHA2
	}
	hello := append([]byte{10}, c.sql.Version+"\x00"...)
	hello = binary.LittleEndian.AppendUint32(hello, 42) // connection id
	hello = append(append(hello, nonce[:8]...), 0)
	hello = binary.LittleEndian.AppendUint16(hello, uint16(capabilities&0xffff))
	hello = append(hello, utf8mb4)
	hello = binary.LittleEndian.AppendUint16(hello, uint16(c.status))
	hello = binary.LittleEndian.AppendUint16(hello, uint16(capabilities>>16))
	hello = append(append(hello, byte(len(nonce)+1)), make([]byte, 10)...)
	hello = append(append(append(hello, nonce[8:]...), 0), plugin+"\x00"...)
	c.send(hello)
	if err := c.writer.Flush(); err != nil {
		return false, err
	}

	packet, err := c.read()
	if err != nil {
		return false, err
	}
	if len(packet) == 32 && binary.LittleEndian.Uint32(packet)&clientSSL != 0 && c.session.TLS != nil {
		if c.reader.Buffered() > 0 {
			return false, errors.New("mysql: data before the TLS handshake")
		}
		secure := tls.Server(c.session.Conn, c.session.TLS)
		c.reader.Reset(secure)
		c.writer.Reset(secure)
		if packet, err = c.read(); err != nil {
			return false, err
		}
	}
	user, password, database, clientPlugin, ok := parseLogin(packet)
	if !ok {
		c.fail(1043, "08S01", "Bad handshake")
		return false, nil
	}
	if database == "" {
		database = c.sql.Database
	}
	attempt := fmt.Sprintf("login user=%s database=%s", user, database)
	s := c.handler.settings
	if s.Auth == "reject" || s.Username != "" && user != s.Username {
		using := "YES"
		if !password {
			using = "NO"
		}
		c.session.Observed(attempt, "refused")
		c.fail(1045, "28000", fmt.Sprintf("Access denied for user '%s'@'%s' (using password: %s)", user, c.host(), using))
		return false, nil
	}
	if !strings.EqualFold(database, s.Database) {
		c.session.Observed(attempt, "refused")
		c.fail(1049, "42000", fmt.Sprintf("Unknown database '%s'", database))
		return false, nil
	}
	c.session.Observed(attempt, "accepted")
	c.sql.User = user
	if clientPlugin == cachingSHA2 && password {
		c.send([]byte{1, 3}) // the password is known already, no further exchange
	}
	c.ok()
	return true, nil
}

// parseLogin reads the user, whether a password is used, the database and the method.
func parseLogin(p []byte) (user string, password bool, database, plugin string, ok bool) {
	if len(p) < 33 {
		return
	}
	capabilities := binary.LittleEndian.Uint32(p)
	rest := string(p[32:])
	user, rest, ok = strings.Cut(rest, "\x00")
	if !ok || rest == "" {
		return user, false, "", "", false
	}
	length := int(rest[0]) // always below 251, so one byte in every variant
	if capabilities&(clientSecure|clientLenencAuth) == 0 || length+1 > len(rest) {
		return user, false, "", "", false
	}
	password, rest = length > 0, rest[1+length:]
	if capabilities&clientConnectWithDB != 0 {
		database, rest, _ = strings.Cut(rest, "\x00")
	}
	if capabilities&clientPluginAuth != 0 {
		plugin, _, _ = strings.Cut(rest, "\x00")
	}
	return user, password, database, plugin, true
}

func (c *conn) host() string {
	if c.session.Source == nil {
		return "localhost"
	}
	host, _, _ := strings.Cut(c.session.Source.String(), ":")
	return host
}

func (c *conn) serve() error {
	for {
		if err := c.writer.Flush(); err != nil {
			return err
		}
		packet, err := c.read()
		if err != nil {
			return err
		}
		if len(packet) == 0 {
			return errors.New("mysql: empty command")
		}
		argument := string(packet[1:])
		switch packet[0] {
		case 0x01: // quit
			return nil
		case 0x02: // use a database
			c.use(argument)
		case 0x03: // query
			c.query(argument, nil, false)
		case 0x04: // list the columns of a table
			table, _, _ := strings.Cut(argument, "\x00")
			if t, ok := c.answer("SELECT * FROM `"+strings.ReplaceAll(table, "`", "")+"`", nil); ok {
				for _, column := range t.Columns {
					c.send(append(c.column(column), 0xfb)) // no default value
				}
				c.eof()
			}
		case 0x0e, 0x1f: // ping, reset the connection
			c.ok()
		case 0x1b: // turn several statements in one query on or off
			c.eof()
		case 0x16:
			c.prepare(argument)
		case 0x17, 0x19, 0x1a: // execute, close, reset a statement
			if len(argument) < 4 {
				c.fail(1210, "HY000", "Incorrect arguments to EXECUTE")
				continue
			}
			id := binary.LittleEndian.Uint32([]byte(argument))
			query, known := c.statements[id]
			switch {
			case packet[0] == 0x19: // close has no answer
				delete(c.statements, id)
			case !known:
				c.fail(1243, "HY000", fmt.Sprintf("Unknown prepared statement handler (%d) given to EXECUTE", id))
			case packet[0] == 0x1a:
				c.ok()
			default:
				c.query(query, readParameters(argument[4:], c.parameters(query)), true)
			}
		default:
			c.session.Observed(fmt.Sprintf("command %#x", packet[0]), "error")
			c.fail(1227, "42000", "Access denied; you need (at least one of) the SUPER privilege(s) for this operation")
		}
	}
}

func (c *conn) use(database string) {
	if !strings.EqualFold(database, c.sql.Database) && !strings.EqualFold(database, "information_schema") {
		c.session.Observed("USE "+database, "error")
		c.fail(1044, "42000", fmt.Sprintf("Access denied for user '%s'@'%%' to database '%s'", c.sql.User, database))
		return
	}
	c.session.Observed("USE "+database, "ok")
	c.ok()
}

// query answers a text query, or an execution of a prepared statement.
func (c *conn) query(query string, parameters []*string, binaryRows bool) {
	words := strings.Fields(sqldata.Normalize(query))
	if len(words) == 0 {
		c.fail(1065, "42000", "Query was empty")
		return
	}
	switch words[0] {
	case "set", "begin", "start", "commit", "rollback", "savepoint", "release":
		switch words[0] {
		case "begin", "start":
			c.committed = c.data
			c.status |= statusInTransaction
		case "commit":
			c.committed = c.data
			c.status &^= statusInTransaction
		case "rollback":
			if !strings.Contains(strings.Join(words, " "), " to ") { // a savepoint
				c.data = c.committed
				c.status &^= statusInTransaction
			}
		case "set":
			if m := autocommit.FindStringSubmatch(query); m != nil {
				if on := m[1] == "1" || strings.EqualFold(m[1], "on"); on {
					c.committed = c.data
					c.status |= statusAutocommit
				} else {
					c.status &^= statusAutocommit
				}
			}
		}
		c.session.Observed(c.data.Redact(query), "ok")
		c.ok()
		return
	case "use":
		c.use(strings.Trim(strings.Join(words[1:], " "), "`"))
		return
	}
	table, ok := c.answer(query, parameters)
	if !ok {
		return
	}
	if len(table.Columns) == 0 {
		c.done(table.Affected, table.LastID)
		return
	}
	c.send(lenencInt(len(table.Columns)))
	for _, column := range table.Columns {
		c.send(c.column(column))
	}
	c.eof()
	for _, row := range table.Rows {
		var packet []byte
		if binaryRows {
			packet = make([]byte, 1+(len(row)+9)/8) // a bit for every NULL
		}
		for i, value := range row {
			switch null := table.Columns[i].Null(value); {
			case null && binaryRows:
				packet[1+(i+2)/8] |= 1 << ((i + 2) % 8)
			case null:
				packet = append(packet, 0xfb)
			case binaryRows:
				packet = append(packet, inBinary(table.Columns[i].Type, value)...)
			default:
				packet = append(packet, lenencString(inText(table.Columns[i].Type, value))...)
			}
		}
		c.send(packet)
	}
	c.eof()
}

// answer finds the rows of a query and logs it, or sends an error.
func (c *conn) answer(query string, parameters []*string) (sqldata.Result, bool) {
	data := c.data.Clone()
	table, err := data.Answer(query, parameters, c.sql)
	redacted := c.data.Redact(query)
	if err == nil && (len(table.Columns) > 0 || table.Action != "select") {
		c.data = data
		if c.status == statusAutocommit { // and no open transaction
			c.committed = data
		}
		c.session.Observed(redacted, "ok")
		return table, true
	}
	c.session.Observed(redacted, "error")
	refused := &sqldata.Error{}
	errors.As(err, &refused)
	switch {
	case refused.Kind == sqldata.NoTable:
		name := refused.Object
		if !strings.Contains(name, ".") {
			name = c.sql.Database + "." + name
		}
		c.fail(1146, "42S02", fmt.Sprintf("Table '%s' doesn't exist", name))
	case refused.Kind == sqldata.NoColumn:
		c.fail(1054, "42S22", fmt.Sprintf("Unknown column '%s' in 'SELECT'", refused.Object))
	case refused.Kind == sqldata.Exists:
		c.fail(1050, "42S01", fmt.Sprintf("Table '%s' already exists", refused.Object))
	case refused.Kind == sqldata.BadValue:
		c.fail(1366, "22007", fmt.Sprintf("Incorrect value: '%s'", refused.Object))
	case refused.Kind == sqldata.Full:
		c.fail(1114, "HY000", "The table is full")
	case refused.Object != "":
		database, table, ok := strings.Cut(refused.Object, ".")
		if !ok {
			database, table = c.sql.Database, refused.Object
		}
		c.fail(1142, "42000", fmt.Sprintf("%s command denied to user '%s'@'%s' for table `%s`.`%s`",
			strings.ToUpper(refused.Action), c.sql.User, c.host(), database, table))
	default:
		c.fail(1227, "42000", "Access denied; you need (at least one of) the SUPER privilege(s) for this operation")
	}
	return table, false
}

// parameters counts the ? outside of strings.
func (c *conn) parameters(query string) int {
	return min(strings.Count(strings.ReplaceAll(c.data.Redact(query), "'?'", ""), "?"), 1<<16-1)
}

func (c *conn) prepare(query string) {
	if c.prepared += len(query); len(c.statements) >= maxStatements || c.prepared > maxPrepared {
		c.fail(1461, "42000", "Can't create more than max_prepared_stmt_count statements (current value: 100)")
		return
	}
	c.lastID++
	c.statements[c.lastID] = query
	parameters := c.parameters(query)
	packet := binary.LittleEndian.AppendUint32([]byte{0}, c.lastID)
	var columns []sqldata.Column
	if table, err := c.data.Clone().Answer(query, nil, c.sql); err == nil {
		columns = table.Columns
	}
	packet = binary.LittleEndian.AppendUint16(packet, uint16(len(columns)))
	packet = binary.LittleEndian.AppendUint16(packet, uint16(parameters))
	c.send(append(packet, 0, 0, 0))
	if parameters > 0 {
		for range parameters {
			c.send(c.column(sqldata.Column{Name: "?"}))
		}
		c.eof()
	}
	if len(columns) > 0 {
		for _, column := range columns {
			c.send(c.column(column))
		}
		c.eof()
	}
}

func (c *conn) column(column sqldata.Column) []byte {
	var p []byte
	for _, s := range []string{"def", c.sql.Database, "", "", column.Name, column.Name} {
		p = append(p, lenencString(s)...)
	}
	p = append(p, 0x0c, utf8mb4, 0)
	p = binary.LittleEndian.AppendUint32(p, 1020) // longest value
	decimals := byte(0)
	if column.Type == sqldata.Numeric {
		decimals = 2
	}
	return append(p, columnTypes[column.Type], 0, 0, decimals, 0, 0)
}

func (c *conn) ok() { c.done(0, 0) }

// done says that a statement without rows succeeded.
func (c *conn) done(affected, lastID int) {
	packet := append(append([]byte{0}, lenencInt(affected)...), lenencInt(lastID)...)
	c.send(append(packet, byte(c.status), 0, 0, 0))
}

func (c *conn) eof() { c.send([]byte{0xfe, 0, 0, byte(c.status), 0}) }

func (c *conn) fail(code uint16, state, message string) {
	packet := binary.LittleEndian.AppendUint16([]byte{0xff}, code)
	c.send(append(packet, "#"+state+message...))
}

func (c *conn) read() ([]byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(c.reader, head[:]); err != nil {
		return nil, err
	}
	length := int(head[0]) | int(head[1])<<8 | int(head[2])<<16
	if length > maxPacket {
		return nil, errors.New("mysql: packet is too long")
	}
	c.sequence = head[3] + 1
	packet := make([]byte, length)
	_, err := io.ReadFull(c.reader, packet)
	return packet, err
}

// send buffers a packet. The buffered writer keeps the first error for Flush.
func (c *conn) send(packet []byte) {
	c.writer.Write([]byte{byte(len(packet)), byte(len(packet) >> 8), byte(len(packet) >> 16), c.sequence})
	c.writer.Write(packet)
	c.sequence++
}

func lenencInt(n int) []byte {
	switch {
	case n < 251:
		return []byte{byte(n)}
	case n < 1<<16:
		return []byte{0xfc, byte(n), byte(n >> 8)}
	}
	return []byte{0xfd, byte(n), byte(n >> 8), byte(n >> 16)}
}

func lenencString(s string) []byte { return append(lenencInt(len(s)), s...) }

var columnTypes = map[sqldata.Type]byte{
	sqldata.Text: 0xfd, sqldata.Int: 0x03, sqldata.Numeric: 0xf6, sqldata.Timestamp: 0x0c, sqldata.Bool: 0x01,
}

func inText(t sqldata.Type, value string) string {
	if t == sqldata.Bool {
		return map[string]string{"t": "1", "f": "0"}[value]
	}
	return value
}

// inBinary writes a value of a prepared statement's result. Profiles only hold values that
// fit their type.
func inBinary(t sqldata.Type, value string) []byte {
	switch t {
	case sqldata.Int:
		n, _ := strconv.Atoi(value)
		return binary.LittleEndian.AppendUint32(nil, uint32(n))
	case sqldata.Bool:
		return []byte{inText(t, value)[0] - '0'}
	case sqldata.Timestamp:
		at, _ := time.Parse(sqldata.TimeLayout, value)
		out := binary.LittleEndian.AppendUint16([]byte{7}, uint16(at.Year()))
		return append(out, byte(at.Month()), byte(at.Day()), byte(at.Hour()), byte(at.Minute()), byte(at.Second()))
	}
	return lenencString(value)
}

// readParameters reads the values of an execution: flags and a count, a bit for every NULL,
// the types, and the values. It stops at a type that it does not know.
func readParameters(body string, count int) []*string {
	start := 5 + (count+7)/8 + 1 + 2*count
	if count == 0 || len(body) < start || body[start-2*count-1] != 1 {
		return nil
	}
	types, rest := body[start-2*count:start], body[start:]
	parameters := make([]*string, count)
	for i := range parameters {
		if body[5+i/8]&(1<<(i%8)) != 0 {
			continue // NULL
		}
		size, number := 0, true
		kind := types[2*i]
		switch kind {
		case 1:
			size = 1
		case 2:
			size = 2
		case 3, 4:
			size = 4
		case 5, 8:
			size = 8
		case 7, 0x0a, 0x0c: // timestamp, date, datetime
			number = false
			if rest == "" {
				return parameters
			}
			size = int(rest[0])
			rest = rest[1:]
		case 0x0f, 0xf6, 0xfc, 0xfd, 0xfe: // strings and decimals, up to 64 KiB
			number = false
			if rest == "" {
				return parameters
			}
			size = int(rest[0])
			rest = rest[1:]
			if size == 0xfc && len(rest) >= 2 {
				size = int(rest[0]) | int(rest[1])<<8
				rest = rest[2:]
			}
		default:
			return parameters
		}
		if len(rest) < size {
			return parameters
		}
		value := rest[:size]
		rest = rest[size:]
		if number {
			var n uint64
			for j := range size {
				n |= uint64(value[j]) << (8 * j)
			}
			switch shift := 64 - 8*size; kind {
			case 4:
				value = strconv.FormatFloat(float64(math.Float32frombits(uint32(n))), 'f', -1, 32)
			case 5:
				value = strconv.FormatFloat(math.Float64frombits(n), 'f', -1, 64)
			default:
				value = strconv.FormatInt(int64(n<<shift)>>shift, 10)
			}
		} else if (kind == 7 || kind == 0x0a || kind == 0x0c) && size >= 4 {
			clock := (value + "\x00\x00\x00")[4:7] // a date has none
			value = fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", int(value[0])|int(value[1])<<8, value[2], value[3], clock[0], clock[1], clock[2])
		}
		parameters[i] = &value
	}
	return parameters
}
