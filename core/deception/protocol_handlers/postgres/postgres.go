// Package postgres imitates a PostgreSQL server (protocol 3.0) with made-up tables. It
// supports the simple and the extended query flow.
package postgres

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
	"github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers/sqldata"
)

const (
	protocol3     = 196608
	cancelRequest = 80877102
	sslRequest    = 80877103
	gssRequest    = 80877104
	maxMessage    = 64 << 10
	maxStatements = 100       // prepared statements, and portals, per session
	maxPrepared   = 256 << 10 // bytes of all statements that a session prepares
)

// Ways to log in.
const (
	authAnyPassword = "any_password" // asks for a password and accepts every one
	authTrust       = "trust"        // does not ask
	authReject      = "reject"       // asks and refuses
)

// Settings of a postgres profile. SET and transaction commands succeed. Statements that the
// made-up database does not understand are refused, as for a role that can only read.
type Settings struct {
	Auth          string                   `json:"auth"`           // default any_password
	Username      string                   `json:"username"`       // the only role; empty: every role exists
	Database      string                   `json:"database"`       // the only database; empty: every one exists
	ServerVersion string                   `json:"server_version"` // default 16.4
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
	s := Settings{Auth: authAnyPassword, ServerVersion: "16.4"}
	if err := protocolhandler.DecodeSettings(raw, &s); err != nil {
		return nil, fmt.Errorf("postgres settings: %w", err)
	}
	if s.Auth != authAnyPassword && s.Auth != authTrust && s.Auth != authReject {
		return nil, fmt.Errorf("postgres settings: unknown auth %q", s.Auth)
	}
	data, err := sqldata.New(sqldata.Postgres, s.Queries, s.Tables)
	if err != nil {
		return nil, fmt.Errorf("postgres settings: %w", err)
	}
	data.Writable = s.Writable
	return &Handler{settings: s, data: data}, nil
}

func (h *Handler) Protocol() string { return "postgres" }

func (h *Handler) Handle(_ context.Context, session protocolhandler.StreamSession) error {
	c := &conn{
		handler: h, session: session, reader: bufio.NewReader(session.Conn), writer: bufio.NewWriter(session.Conn),
		data: h.data, status: 'I', statements: make(map[string]statement), portals: make(map[string]portal),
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

var parameter = regexp.MustCompile(`\$(\d{1,3})\b`)

// statement is a prepared query and the types of its parameters, as far as the client says.
type statement struct {
	query string
	types string // four bytes each
}

// portal is a query that is ready to run.
type portal struct {
	query      string
	parameters []*string
	binary     []bool // format of the result columns; one entry stands for all
}

func (p portal) inBinary(column int) bool {
	if len(p.binary) == 1 {
		column = 0
	}
	return column < len(p.binary) && p.binary[column]
}

type conn struct {
	handler    *Handler
	session    protocolhandler.StreamSession
	reader     *bufio.Reader
	writer     *bufio.Writer
	sql        sqldata.Session
	data       *sqldata.Data // replaced by every change
	before     *sqldata.Data // for ROLLBACK, nil outside of a transaction
	status     byte          // transaction: I idle, T open, E failed
	statements map[string]statement
	portals    map[string]portal
	prepared   int  // bytes
	skip       bool // after an error, until Sync
}

// login runs the start-up handshake. It returns false if the client was refused.
func (c *conn) login() (bool, error) {
	parameters := map[string]string{}
	encrypted := false
	for attempt := 0; ; attempt++ {
		var head [8]byte
		if _, err := io.ReadFull(c.reader, head[:]); err != nil {
			return false, err
		}
		length, code := binary.BigEndian.Uint32(head[:4]), binary.BigEndian.Uint32(head[4:])
		if length < 8 || length > maxMessage {
			return false, errors.New("postgres: invalid length of the startup packet")
		}
		body := make([]byte, length-8)
		if _, err := io.ReadFull(c.reader, body); err != nil {
			return false, err
		}
		if (code == sslRequest || code == gssRequest) && attempt < 2 {
			secure := code == sslRequest && c.session.TLS != nil && !encrypted
			if secure {
				c.writer.WriteByte('S')
			} else {
				c.writer.WriteByte('N')
			}
			if err := c.writer.Flush(); err != nil {
				return false, err
			}
			if secure {
				if c.reader.Buffered() > 0 {
					return false, errors.New("postgres: data before the TLS handshake")
				}
				encrypted = true
				conn := tls.Server(c.session.Conn, c.session.TLS)
				c.reader.Reset(conn)
				c.writer.Reset(conn)
			}
			continue
		}
		if code == cancelRequest { // nothing runs long enough to cancel
			return false, nil
		}
		if code>>16 != protocol3>>16 {
			c.fail("FATAL", "0A000", fmt.Sprintf("unsupported frontend protocol %d.%d", code>>16, code&0xffff))
			return false, nil
		}
		fields := strings.Split(string(body), "\x00")
		for i := 0; i+1 < len(fields) && fields[i] != ""; i += 2 {
			parameters[fields[i]] = fields[i+1]
		}
		break
	}
	user, database := parameters["user"], parameters["database"]
	if database == "" {
		database = user
	}
	attempt := fmt.Sprintf("login user=%s database=%s", user, database)
	s := c.handler.settings
	if s.Auth != authTrust {
		c.send('R', int32bytes(3)) // clear-text password
		if err := c.writer.Flush(); err != nil {
			return false, err
		}
		kind, _, err := c.read()
		if err != nil {
			c.session.Observed(attempt, "no password sent")
			return false, err
		}
		if kind != 'p' || s.Auth == authReject || (s.Username != "" && user != s.Username) {
			c.session.Observed(attempt, "refused")
			c.fail("FATAL", "28P01", fmt.Sprintf("password authentication failed for user %q", user))
			return false, nil
		}
	} else if s.Username != "" && user != s.Username {
		c.session.Observed(attempt, "refused")
		c.fail("FATAL", "28000", fmt.Sprintf("role %q does not exist", user))
		return false, nil
	}
	if s.Database != "" && database != s.Database {
		c.session.Observed(attempt, "refused")
		c.fail("FATAL", "3D000", fmt.Sprintf("database %q does not exist", database))
		return false, nil
	}
	c.session.Observed(attempt, "accepted")
	c.sql = sqldata.Session{User: user, Database: database, Version: s.ServerVersion}
	c.send('R', int32bytes(0))
	for _, p := range [][2]string{{"server_version", s.ServerVersion}, {"server_encoding", "UTF8"}, {"client_encoding", "UTF8"},
		{"DateStyle", "ISO, MDY"}, {"integer_datetimes", "on"}, {"standard_conforming_strings", "on"}, {"TimeZone", "UTC"}} {
		c.send('S', cstrings(p[0], p[1]))
	}
	c.send('K', append(int32bytes(4711), int32bytes(815)...)) // for cancel requests, which are ignored
	c.ready()
	return true, nil
}

func (c *conn) serve() error {
	for {
		// Answers are sent when the client waits for them.
		if c.reader.Buffered() == 0 {
			if err := c.writer.Flush(); err != nil {
				return err
			}
		}
		kind, body, err := c.read()
		if err != nil {
			return err
		}
		switch kind {
		case 'X':
			return nil
		case 'Q':
			c.skip = false
			text, _, _ := strings.Cut(string(body), "\x00")
			if result, ok := c.lookup(portal{query: text}); ok {
				if len(result.Columns) > 0 {
					c.describe(result, portal{})
				}
				c.execute(result, portal{})
			}
			c.ready()
			continue
		case 'S':
			c.skip = false
			c.ready()
			continue
		}
		if !c.skip {
			c.extended(kind, body)
		}
	}
}

// extended handles one step of the extended query flow, which most drivers use.
func (c *conn) extended(kind byte, body []byte) {
	first, rest, _ := strings.Cut(string(body), "\x00")
	second, _, _ := strings.Cut(rest, "\x00")
	switch kind {
	case 'P': // parse: statement name, query
		if c.prepared += len(body); len(c.statements) >= maxStatements || c.prepared > maxPrepared {
			c.statementError("53200", "out of memory")
			return
		}
		c.statements[first] = statement{second, rest[min(len(second)+3, len(rest)):]}
		c.send('1', nil)
	case 'B': // bind: portal name, statement name
		prepared, ok := c.statements[second]
		if !ok || len(c.portals) >= maxStatements {
			c.statementError("26000", fmt.Sprintf("prepared statement %q does not exist", second))
			return
		}
		parameters, formats := readBind(rest[min(len(second)+1, len(rest)):], prepared.types)
		c.portals[first] = portal{prepared.query, parameters, formats}
		c.send('2', nil)
	case 'D': // describe a statement or portal
		if first == "" {
			c.statementError("08P01", "invalid DESCRIBE message")
			return
		}
		described, ok := c.portals[first[1:]]
		if first[0] == 'S' {
			var prepared statement
			prepared, ok = c.statements[first[1:]]
			described = portal{query: prepared.query}
		}
		if !ok {
			c.statementError("34000", fmt.Sprintf("portal %q does not exist", first[1:]))
			return
		}
		if first[0] == 'S' {
			c.send('t', parameterTypes(described.query))
		}
		if result, _, _ := c.result(described); len(result.Columns) > 0 {
			c.describe(result, described)
		} else {
			c.send('n', nil) // no columns
		}
	case 'E': // execute a portal
		portal, ok := c.portals[first]
		if !ok {
			c.statementError("34000", fmt.Sprintf("portal %q does not exist", first))
			return
		}
		if result, ok := c.lookup(portal); ok {
			c.execute(result, portal)
		}
	case 'C': // close
		if first != "" && first[0] == 'S' {
			delete(c.statements, first[1:])
		} else if first != "" {
			delete(c.portals, first[1:])
		}
		c.send('3', nil)
	case 'H': // flush
		_ = c.writer.Flush()
	default:
		c.statementError("08P01", fmt.Sprintf("invalid frontend message type %d", kind))
	}
}

type result struct {
	sqldata.Table
	tag    string
	status byte // transaction status afterwards, 0: unchanged
}

// result finds the answer to a query and the data afterwards, without a change of c.
func (c *conn) result(p portal) (result, *sqldata.Data, error) {
	query := p.query
	word, _, _ := strings.Cut(sqldata.Normalize(query), " ")
	switch word {
	case "":
		return result{}, nil, nil
	case "begin", "start":
		return result{tag: "BEGIN", status: 'T'}, nil, nil
	case "commit", "end":
		return result{tag: "COMMIT", status: 'I'}, nil, nil
	case "savepoint", "release":
		return result{tag: strings.ToUpper(word)}, nil, nil
	case "rollback", "abort":
		if strings.Contains(sqldata.Normalize(query), " to ") { // a savepoint
			return result{tag: "ROLLBACK", status: 'T'}, nil, nil
		}
		return result{tag: "ROLLBACK", status: 'I'}, nil, nil
	case "set", "reset", "discard", "deallocate":
		return result{tag: strings.ToUpper(word)}, nil, nil
	}
	data := c.data.Clone()
	answer, err := data.Answer(query, p.parameters, c.sql)
	tag := strings.ToUpper(answer.Action)
	switch answer.Action {
	case "select":
		tag = fmt.Sprintf("SELECT %d", len(answer.Rows))
	case "insert":
		tag = fmt.Sprintf("INSERT 0 %d", answer.Affected)
	case "update", "delete":
		tag = fmt.Sprintf("%s %d", tag, answer.Affected)
	}
	return result{Table: answer.Table, tag: tag}, data, err
}

// lookup finds the answer to a query and logs it, or sends an error.
func (c *conn) lookup(p portal) (result, bool) {
	r, data, err := c.result(p)
	redacted := c.data.Redact(p.query)
	if c.status == 'E' && r.tag != "ROLLBACK" && r.tag != "COMMIT" {
		c.session.Observed(redacted, "error")
		c.statementError("25P02", "current transaction is aborted, commands ignored until end of transaction block")
		return r, false
	}
	if refused := (&sqldata.Error{}); errors.As(err, &refused) {
		c.session.Observed(redacted, "error")
		switch {
		case refused.Kind == sqldata.NoTable:
			c.statementError("42P01", fmt.Sprintf("relation %q does not exist", refused.Object))
		case refused.Kind == sqldata.NoColumn:
			c.statementError("42703", fmt.Sprintf("column %q does not exist", refused.Object))
		case refused.Kind == sqldata.Exists:
			c.statementError("42P07", fmt.Sprintf("relation %q already exists", refused.Object))
		case refused.Kind == sqldata.BadValue:
			c.statementError("22P02", fmt.Sprintf("invalid input syntax for type %s: %q", typeNames[refused.Type], refused.Object))
		case refused.Kind == sqldata.Full:
			c.statementError("53100", "could not extend file: No space left on device")
		case refused.Object != "":
			c.statementError("42501", "permission denied for table "+refused.Object)
		default:
			c.statementError("42501", "permission denied")
		}
		return r, false
	}
	c.session.Observed(redacted, "ok")
	if c.status == 'E' && r.tag == "COMMIT" {
		r.tag = "ROLLBACK"
	}
	switch {
	case r.status == 'T' && c.status == 'I':
		c.before = c.data
	case r.status == 'I':
		if r.tag == "ROLLBACK" && c.before != nil {
			c.data = c.before
		}
		c.before = nil
	case data != nil:
		c.data = data
	}
	if r.status != 0 {
		c.status = r.status
	}
	return r, true
}

func (c *conn) describe(r result, p portal) {
	data := int16bytes(len(r.Columns))
	for i, column := range r.Columns {
		kind := columnTypes[column.Type]
		data = append(data, cstrings(column.Name)...)
		data = append(data, make([]byte, 6)...) // table and column number
		data = append(data, int32bytes(kind.oid)...)
		data = append(data, int16bytes(kind.size)...)
		data = append(data, int32bytes(-1)...) // no type modifier
		format := 0
		if p.inBinary(i) {
			format = 1
		}
		data = append(data, int16bytes(format)...)
	}
	c.send('T', data)
}

func (c *conn) execute(r result, p portal) {
	if r.tag == "" {
		c.send('I', nil) // empty query
		return
	}
	for _, row := range r.Rows {
		data := int16bytes(len(row))
		for i, value := range row {
			column := r.Columns[i]
			if column.Null(value) {
				data = append(data, int32bytes(-1)...)
				continue
			}
			encoded := []byte(value)
			if p.inBinary(i) {
				encoded = inBinary(column.Type, value)
			}
			data = append(data, int32bytes(len(encoded))...)
			data = append(data, encoded...)
		}
		c.send('D', data)
	}
	c.send('C', cstrings(r.tag))
}

// parameterTypes says that every $n of a query is text.
func parameterTypes(query string) []byte {
	highest := 0
	for _, m := range parameter.FindAllStringSubmatch(query, -1) {
		n := 0
		fmt.Sscan(m[1], &n)
		highest = max(highest, n)
	}
	data := int16bytes(highest)
	for range highest {
		data = append(data, int32bytes(columnTypes[sqldata.Text].oid)...)
	}
	return data
}

func (c *conn) ready() { c.send('Z', []byte{c.status}) }

func (c *conn) statementError(code, message string) {
	c.skip = true
	if c.status == 'T' {
		c.status = 'E'
	}
	c.fail("ERROR", code, message)
}

func (c *conn) fail(severity, code, message string) {
	c.send('E', append(cstrings("S"+severity, "V"+severity, "C"+code, "M"+message), 0))
}

func (c *conn) read() (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(c.reader, head[:]); err != nil {
		return 0, nil, err
	}
	length := binary.BigEndian.Uint32(head[1:])
	if length < 4 || length > maxMessage {
		return 0, nil, errors.New("postgres: invalid message length")
	}
	body := make([]byte, length-4)
	_, err := io.ReadFull(c.reader, body)
	return head[0], body, err
}

// send buffers a message. The buffered writer keeps the first error for Flush.
func (c *conn) send(kind byte, body []byte) {
	c.writer.WriteByte(kind)
	c.writer.Write(int32bytes(len(body) + 4))
	c.writer.Write(body)
}

func int32bytes(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(int32(n))) }
func int16bytes(n int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(int16(n))) }

func cstrings(values ...string) []byte {
	var out []byte
	for _, v := range values {
		out = append(append(out, strings.ReplaceAll(v, "\x00", "")...), 0)
	}
	return out
}
