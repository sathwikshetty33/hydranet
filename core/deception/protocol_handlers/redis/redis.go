package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const maxRESPLine = 1 << 20

type Handler struct {
	mu     sync.RWMutex
	values map[string]map[string]string
}

func NewHandler() *Handler          { return &Handler{values: make(map[string]map[string]string)} }
func (h *Handler) Protocol() string { return "redis" }

func (h *Handler) Handle(ctx context.Context, session protocolhandler.StreamSession) error {
	return h.HandleProfile(ctx, session, protocolhandler.ServiceProfile{})
}

func (h *Handler) HandleProfile(ctx context.Context, session protocolhandler.StreamSession, profile protocolhandler.ServiceProfile) error {
	reader := bufio.NewReader(session.Conn)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		args, err := readCommand(reader)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read Redis command: %w", err)
		}
		response := h.execute(profile, args)
		if err := writeAll(session.Conn, response); err != nil {
			return fmt.Errorf("write Redis response: %w", err)
		}
	}
}

func readCommand(r *bufio.Reader) ([][]byte, error) {
	prefix, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if prefix != '*' {
		line, err := readLineAfterPrefix(r, prefix)
		if err != nil {
			return nil, err
		}
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			return nil, errors.New("empty inline command")
		}
		args := make([][]byte, len(fields))
		for i := range fields {
			args[i] = []byte(fields[i])
		}
		return args, nil
	}
	countLine, err := readLine(r)
	if err != nil {
		return nil, err
	}
	count, err := strconv.Atoi(string(countLine))
	if err != nil || count < 1 || count > 1024 {
		return nil, errors.New("invalid RESP array length")
	}
	args := make([][]byte, count)
	for i := 0; i < count; i++ {
		kind, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if kind != '$' {
			return nil, errors.New("Redis command elements must be bulk strings")
		}
		lengthLine, err := readLine(r)
		if err != nil {
			return nil, err
		}
		length, err := strconv.Atoi(string(lengthLine))
		if err != nil || length < 0 || length > maxRESPLine {
			return nil, errors.New("invalid RESP bulk length")
		}
		args[i] = make([]byte, length+2)
		if _, err := io.ReadFull(r, args[i]); err != nil {
			return nil, err
		}
		if args[i][length] != '\r' || args[i][length+1] != '\n' {
			return nil, errors.New("malformed RESP bulk terminator")
		}
		args[i] = args[i][:length]
	}
	return args, nil
}

func readLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	if len(line) > maxRESPLine || len(line) < 2 || line[len(line)-2] != '\r' {
		return nil, errors.New("malformed or oversized RESP line")
	}
	return line[:len(line)-2], nil
}

func readLineAfterPrefix(r *bufio.Reader, prefix byte) ([]byte, error) {
	line, err := readLine(r)
	if err != nil {
		return nil, err
	}
	return append([]byte{prefix}, line...), nil
}

func (h *Handler) execute(profile protocolhandler.ServiceProfile, args [][]byte) []byte {
	command := strings.ToUpper(string(args[0]))
	if len(profile.Redis.CommandList) != 0 {
		allowed := false
		for _, configured := range profile.Redis.CommandList {
			if strings.EqualFold(configured, command) {
				allowed = true
				break
			}
		}
		if !allowed {
			return redisError("unknown command '" + strings.ToLower(command) + "'")
		}
	}
	values := profile.Redis.Values
	key := func(i int) string {
		if len(args) > i {
			return string(args[i])
		}
		return ""
	}
	switch command {
	case "PING":
		if len(args) == 1 {
			return []byte("+PONG\r\n")
		}
		if len(args) == 2 {
			return bulk(args[1])
		}
		return redisError("wrong number of arguments for 'ping' command")
	case "ECHO":
		if len(args) != 2 {
			return redisError("wrong number of arguments for 'echo' command")
		}
		return bulk(args[1])
	case "INFO":
		info := profile.Redis.Info
		if info == "" {
			info = "# Server\r\nredis_version:7.2.0\r\nredis_mode:standalone\r\n"
		}
		return bulk([]byte(info))
	case "CLIENT":
		if len(args) < 2 {
			return redisError("wrong number of arguments for 'client' command")
		}
		switch strings.ToUpper(key(1)) {
		case "ID":
			return []byte(":1\r\n")
		case "INFO":
			return bulk([]byte("id=1 addr=127.0.0.1:0 laddr=127.0.0.1:6379 name= age=0 idle=0 flags=N db=0 sub=0 psub=0 multi=-1 qbuf=0 qbuf-free=0 argv-mem=0 obl=0 oll=0 omem=0 tot-mem=0 events=r cmd=client\r\n"))
		case "SETINFO", "SETNAME", "KILL", "PAUSE":
			return []byte("+OK\r\n")
		default:
			return redisError("unsupported CLIENT subcommand")
		}
	case "COMMAND":
		commands := profile.Redis.CommandList
		if len(commands) == 0 {
			commands = []string{"ping", "echo", "info", "client", "command", "config", "get", "set"}
		}
		out := []byte(fmt.Sprintf("*%d\r\n", len(commands)))
		for _, name := range commands {
			out = append(out, bulk([]byte(strings.ToLower(name)))...)
		}
		return out
	case "CONFIG":
		if len(args) == 3 && strings.EqualFold(key(1), "GET") {
			value, ok := profile.Redis.Config[key(2)]
			if !ok {
				return []byte("*0\r\n")
			}
			return []byte("*2\r\n" + string(bulk(args[2])) + string(bulk([]byte(value))))
		}
		if len(args) == 4 && strings.EqualFold(key(1), "SET") {
			return []byte("+OK\r\n")
		}
		return redisError("unsupported CONFIG command")
	case "GET":
		if len(args) != 2 {
			return redisError("wrong number of arguments for 'get' command")
		}
		if value, ok := h.get(profile.Name, key(1)); ok {
			return bulk([]byte(value))
		}
		if value, ok := values[key(1)]; ok {
			return bulk([]byte(value))
		}
		return []byte("$-1\r\n")
	case "SET":
		if len(args) != 3 {
			return redisError("wrong number of arguments for 'set' command")
		}
		h.set(profile.Name, key(1), key(2))
		return []byte("+OK\r\n")
	default:
		return redisError("unknown command '" + strings.ToLower(command) + "'")
	}
}

func (h *Handler) get(profile, key string) (string, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	value, ok := h.values[profile][key]
	return value, ok
}

func (h *Handler) set(profile, key, value string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.values[profile] == nil {
		h.values[profile] = make(map[string]string)
	}
	h.values[profile][key] = value
}

func bulk(value []byte) []byte { return []byte(fmt.Sprintf("$%d\r\n%s\r\n", len(value), value)) }

func writeAll(w io.Writer, value []byte) error {
	for len(value) > 0 {
		n, err := w.Write(value)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		value = value[n:]
	}
	return nil
}

func redisError(message string) []byte {
	return []byte("-ERR " + strings.ReplaceAll(message, "\r", "") + "\r\n")
}
