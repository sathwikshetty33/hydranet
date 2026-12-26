// Package redis imitates a small part of a Redis server (RESP2 and RESP3).
package redis

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const (
	maxArguments = 1024
	maxCommand   = 64 << 10  // bytes in all arguments of one command
	maxStored    = 256 << 10 // bytes of keys and values that a session can SET
)

// Settings of a redis profile.
type Settings struct {
	Info   string            `json:"info"`   // answer to INFO
	Values map[string]string `json:"values"` // string keys
	Config map[string]string `json:"config"` // answers to CONFIG GET
}

type Handler struct{ settings Settings }

func New(raw json.RawMessage) (protocolhandler.StreamHandler, error) {
	s := Settings{Info: "# Server\r\nredis_version:7.2.5\r\nredis_mode:standalone\r\n"}
	if err := protocolhandler.DecodeSettings(raw, &s); err != nil {
		return nil, fmt.Errorf("redis settings: %w", err)
	}
	return &Handler{settings: s}, nil
}

func (h *Handler) Protocol() string { return "redis" }

func (h *Handler) Handle(_ context.Context, session protocolhandler.StreamSession) error {
	session.StartTLS()
	reader := bufio.NewReader(session.Conn)
	state := newState(h.settings)
	for {
		args, err := readCommand(reader)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			var protocolError protocolError
			if errors.As(err, &protocolError) {
				session.Observed("malformed command", "error")
				_, _ = session.Conn.Write([]byte("-ERR Protocol error: " + string(protocolError) + "\r\n"))
			}
			return err
		}
		if len(args) == 0 { // Redis ignores empty commands
			continue
		}
		answer, quit := state.execute(args)
		outcome := "ok"
		if answer[0] == '-' {
			outcome = "error"
		}
		session.Observed(summary(args), outcome)
		if _, err := session.Conn.Write(answer); err != nil {
			return err
		}
		if quit {
			return nil
		}
	}
}

// summary names the command and what it is about, but no values or passwords.
func summary(args []string) string {
	command := strings.ToUpper(args[0])
	switch {
	case len(args) == 1:
		return command
	case slices.Contains([]string{"GET", "SET", "DEL", "EXISTS", "TYPE", "KEYS", "SELECT"}, command):
		return command + " " + args[1]
	case command == "CONFIG" && len(args) > 2:
		return command + " " + args[1] + " " + args[2]
	case command == "CONFIG" || command == "CLIENT":
		return command + " " + args[1]
	}
	return fmt.Sprintf("%s (%d arguments)", command, len(args)-1)
}

type protocolError string

func (e protocolError) Error() string { return "redis protocol: " + string(e) }

// readCommand reads one command: an array of bulk strings, or a line of words.
func readCommand(r *bufio.Reader) ([]string, error) {
	line, err := readLine(r)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(line, "*") {
		return strings.Fields(line), nil
	}
	count, err := strconv.Atoi(line[1:])
	if err != nil || count > maxArguments {
		return nil, protocolError("invalid multibulk length")
	}
	var args []string
	for left := maxCommand; count > 0; count-- {
		line, err := readLine(r)
		if err != nil {
			return nil, unexpected(err)
		}
		if !strings.HasPrefix(line, "$") {
			return nil, protocolError("expected '$'")
		}
		length, err := strconv.Atoi(line[1:])
		if err != nil || length < 0 || length > left {
			return nil, protocolError("invalid bulk length")
		}
		left -= length
		data := make([]byte, length+2)
		if _, err := io.ReadFull(r, data); err != nil {
			return nil, unexpected(err)
		}
		if string(data[length:]) != "\r\n" {
			return nil, protocolError("invalid bulk length")
		}
		args = append(args, string(data[:length]))
	}
	return args, nil
}

// readLine reads up to the buffer size of the reader.
func readLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return "", protocolError("too big inline request")
	}
	if err != nil {
		if len(line) > 0 {
			return "", unexpected(err)
		}
		return "", err
	}
	return strings.TrimRight(string(line), "\r\n"), nil
}

func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}

// state is what one session sees. Its changes are not visible to others.
type state struct {
	settings Settings
	values   map[string]string
	stored   int
	resp3    bool
}

func newState(s Settings) *state {
	values := maps.Clone(s.Values)
	if values == nil {
		values = make(map[string]string)
	}
	return &state{settings: s, values: values}
}

func (s *state) execute(args []string) (answer []byte, quit bool) {
	command, rest := strings.ToLower(args[0]), args[1:]
	arity := map[string][2]int{ // least and most arguments
		"ping": {0, 1}, "echo": {1, 1}, "auth": {1, 2}, "select": {1, 1}, "quit": {0, 0}, "info": {0, maxArguments},
		"hello": {0, 7}, "client": {1, maxArguments}, "command": {0, maxArguments}, "config": {2, maxArguments}, "dbsize": {0, 0},
		"keys": {1, 1}, "get": {1, 1}, "set": {2, 2}, "del": {1, maxArguments}, "exists": {1, maxArguments}, "type": {1, 1},
	}
	limits, ok := arity[command]
	if !ok {
		var quoted strings.Builder
		for _, a := range rest[:min(len(rest), 8)] {
			fmt.Fprintf(&quoted, "'%.64s' ", a)
		}
		return failure(fmt.Sprintf("unknown command '%.64s', with args beginning with: %s", args[0], quoted.String())), false
	}
	if len(rest) < limits[0] || len(rest) > limits[1] {
		return failure("wrong number of arguments for '" + command + "' command"), false
	}
	switch command {
	case "ping":
		if len(rest) == 1 {
			return bulk(rest[0]), false
		}
		return []byte("+PONG\r\n"), false
	case "echo":
		return bulk(rest[0]), false
	case "auth", "select":
		return []byte("+OK\r\n"), false
	case "quit":
		return []byte("+OK\r\n"), true
	case "info":
		return bulk(s.settings.Info), false
	case "hello":
		return s.hello(rest), false
	case "client":
		if strings.EqualFold(rest[0], "id") {
			return integer(1), false
		}
		return []byte("+OK\r\n"), false
	case "command":
		return array(nil), false
	case "config":
		if !strings.EqualFold(rest[0], "get") {
			return []byte("+OK\r\n"), false // changes nothing
		}
		var found [][]byte
		for _, name := range slices.Sorted(maps.Keys(s.settings.Config)) {
			if match(rest[1], name) {
				found = append(found, bulk(name), bulk(s.settings.Config[name]))
			}
		}
		return s.pairs(found), false
	case "dbsize":
		return integer(len(s.values)), false
	case "keys":
		var found []string
		for _, key := range slices.Sorted(maps.Keys(s.values)) {
			if match(rest[0], key) {
				found = append(found, key)
			}
		}
		return array(found), false
	case "get":
		value, ok := s.values[rest[0]]
		if !ok && s.resp3 {
			return []byte("_\r\n"), false
		}
		if !ok {
			return []byte("$-1\r\n"), false
		}
		return bulk(value), false
	case "set":
		if s.stored += len(rest[0]) + len(rest[1]); s.stored > maxStored {
			s.stored = maxStored
			return []byte("-OOM command not allowed when used memory > 'maxmemory'.\r\n"), false
		}
		s.values[rest[0]] = rest[1]
		return []byte("+OK\r\n"), false
	case "del", "exists":
		count := 0
		for _, key := range rest {
			if _, ok := s.values[key]; ok {
				count++
				if command == "del" {
					delete(s.values, key)
				}
			}
		}
		return integer(count), false
	default: // type
		if _, ok := s.values[rest[0]]; ok {
			return []byte("+string\r\n"), false
		}
		return []byte("+none\r\n"), false
	}
}

// hello chooses the protocol version. It can also log in, which always succeeds.
func (s *state) hello(rest []string) []byte {
	if len(rest) > 0 {
		if rest[0] != "2" && rest[0] != "3" {
			return []byte("-NOPROTO unsupported protocol version\r\n")
		}
		s.resp3 = rest[0] == "3"
	}
	version := "7.2.5"
	if _, after, ok := strings.Cut(s.settings.Info, "redis_version:"); ok {
		version, _, _ = strings.Cut(after, "\n")
		version = strings.TrimSpace(version)
	}
	protocol := 2
	if s.resp3 {
		protocol = 3
	}
	return s.pairs([][]byte{bulk("server"), bulk("redis"), bulk("version"), bulk(version), bulk("proto"), integer(protocol),
		bulk("id"), integer(1), bulk("mode"), bulk("standalone"), bulk("role"), bulk("master"), bulk("modules"), array(nil)})
}

// pairs is a map in RESP3 and a list in RESP2.
func (s *state) pairs(values [][]byte) []byte {
	out := fmt.Appendf(nil, "*%d\r\n", len(values))
	if s.resp3 {
		out = fmt.Appendf(nil, "%%%d\r\n", len(values)/2)
	}
	return append(out, bytes.Join(values, nil)...)
}

func match(pattern, name string) bool {
	if len(pattern) > 256 {
		return false
	}
	ok, err := path.Match(strings.ReplaceAll(pattern, "/", "\x00"), strings.ReplaceAll(name, "/", "\x00"))
	return ok && err == nil
}

func bulk(value string) []byte   { return fmt.Appendf(nil, "$%d\r\n%s\r\n", len(value), value) }
func integer(n int) []byte       { return fmt.Appendf(nil, ":%d\r\n", n) }
func failure(text string) []byte { return []byte("-ERR " + oneLine(text) + "\r\n") }

func array(values []string) []byte {
	out := fmt.Appendf(nil, "*%d\r\n", len(values))
	for _, v := range values {
		out = append(out, bulk(v)...)
	}
	return out
}

func oneLine(s string) string { return strings.NewReplacer("\r", " ", "\n", " ").Replace(s) }
