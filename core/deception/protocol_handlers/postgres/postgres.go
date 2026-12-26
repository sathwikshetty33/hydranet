package postgres

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"

	protocolhandler "github.com/sathwikshetty33/hydranet/core/deception/protocol_handlers"
)

const (
	protocolVersion3 = 196608
	sslRequestCode   = 80877103
	gssRequestCode   = 80877104
	maxPacketSize    = 1 << 20
)

type Handler struct{}

func NewHandler() *Handler          { return &Handler{} }
func (h *Handler) Protocol() string { return "postgres" }
func (h *Handler) Handle(ctx context.Context, session protocolhandler.StreamSession) error {
	return h.HandleProfile(ctx, session, protocolhandler.ServiceProfile{})
}

func (h *Handler) HandleProfile(ctx context.Context, session protocolhandler.StreamSession, profile protocolhandler.ServiceProfile) error {
	conn := session.Conn
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		packet, code, err := readStartup(conn)
		if err != nil {
			return fmt.Errorf("read PostgreSQL startup packet: %w", err)
		}
		if code == sslRequestCode || code == gssRequestCode {
			if err := writeAll(conn, []byte{'N'}); err != nil {
				return err
			}
			continue
		}
		if code != protocolVersion3 {
			return writeError(conn, "FATAL", "unsupported protocol version")
		}
		params, err := parseStartup(packet)
		if err != nil {
			return writeError(conn, "FATAL", "malformed startup packet")
		}
		if profile.PostgreSQL.Username != "" && params["user"] != profile.PostgreSQL.Username {
			return writeError(conn, "FATAL", "role does not exist")
		}
		if profile.PostgreSQL.Database != "" && params["database"] != profile.PostgreSQL.Database {
			return writeError(conn, "FATAL", "database does not exist")
		}
		if !profile.PostgreSQL.AuthenticationOK {
			return writeError(conn, "FATAL", "password authentication failed")
		}
		if err := writeMessage(conn, 'R', int32(0)); err != nil {
			return err
		}
		version := profile.PostgreSQL.ServerVersion
		if version == "" {
			version = "15.4"
		}
		if err := writeCStringMessage(conn, 'S', "server_version", version); err != nil {
			return err
		}
		if err := writeCStringMessage(conn, 'S', "client_encoding", "UTF8"); err != nil {
			return err
		}
		if err := writeMessage(conn, 'Z', byte('I')); err != nil {
			return err
		}
		return h.serveQueries(ctx, conn, profile)
	}
}

func (h *Handler) serveQueries(ctx context.Context, conn net.Conn, profile protocolhandler.ServiceProfile) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		kind, payload, err := readMessage(conn)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("read PostgreSQL message: %w", err)
		}
		switch kind {
		case 'X':
			return nil
		case 'Q':
			query := strings.TrimRight(string(payload), "\x00")
			result, ok := lookupQuery(profile.PostgreSQL.QueryResults, query)
			if !ok {
				if err := writeError(conn, "ERROR", "unsupported synthetic query"); err != nil {
					return err
				}
				if err := writeMessage(conn, 'Z', byte('I')); err != nil {
					return err
				}
				continue
			}
			if err := writeTextResult(conn, result); err != nil {
				return err
			}
		default:
			if err := writeError(conn, "ERROR", "unsupported frontend message"); err != nil {
				return err
			}
		}
	}
}

func readStartup(conn net.Conn) ([]byte, int32, error) {
	var lengthBytes [4]byte
	if _, err := io.ReadFull(conn, lengthBytes[:]); err != nil {
		return nil, 0, err
	}
	length := int(binary.BigEndian.Uint32(lengthBytes[:]))
	if length < 8 || length > maxPacketSize {
		return nil, 0, errors.New("invalid startup packet length")
	}
	packet := make([]byte, length-4)
	if _, err := io.ReadFull(conn, packet); err != nil {
		return nil, 0, err
	}
	return packet[4:], int32(binary.BigEndian.Uint32(packet[:4])), nil
}

func parseStartup(data []byte) (map[string]string, error) {
	params := make(map[string]string)
	parts := strings.Split(string(data), "\x00")
	if len(parts) < 2 || parts[len(parts)-1] != "" {
		return nil, errors.New("startup parameters are not terminated")
	}
	for i := 0; i+1 < len(parts)-1; i += 2 {
		if parts[i] == "" {
			break
		}
		params[parts[i]] = parts[i+1]
	}
	return params, nil
}

func readMessage(conn net.Conn) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(conn, header[:1]); err != nil {
		return 0, nil, err
	}
	if _, err := io.ReadFull(conn, header[1:]); err != nil {
		return 0, nil, err
	}
	length := int(binary.BigEndian.Uint32(header[1:]))
	if length < 4 || length > maxPacketSize {
		return 0, nil, errors.New("invalid message length")
	}
	payload := make([]byte, length-4)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

func writeMessage(conn net.Conn, kind byte, payload ...any) error {
	data := make([]byte, 0, 16)
	for _, value := range payload {
		switch v := value.(type) {
		case int32:
			var b [4]byte
			binary.BigEndian.PutUint32(b[:], uint32(v))
			data = append(data, b[:]...)
		case byte:
			data = append(data, v)
		}
	}
	message := make([]byte, 5+len(data))
	message[0] = kind
	binary.BigEndian.PutUint32(message[1:5], uint32(4+len(data)))
	copy(message[5:], data)
	return writeAll(conn, message)
}

func writeCStringMessage(conn net.Conn, kind byte, values ...string) error {
	data := make([]byte, 0)
	for _, value := range values {
		data = append(data, value...)
		data = append(data, 0)
	}
	message := make([]byte, 5+len(data))
	message[0] = kind
	binary.BigEndian.PutUint32(message[1:5], uint32(4+len(data)))
	copy(message[5:], data)
	return writeAll(conn, message)
}

func writeError(conn net.Conn, severity, message string) error {
	code := "28000"
	if severity == "ERROR" {
		code = "42601"
	}
	if message == "unsupported protocol version" || message == "malformed startup packet" {
		code = "08P01"
	}
	data := []byte{'S'}
	data = append(data, severity...)
	data = append(data, 0)
	data = append(data, 'C')
	data = append(data, code...)
	data = append(data, 0)
	data = append(data, 'M')
	data = append(data, message...)
	data = append(data, 0, 0)
	packet := make([]byte, 5+len(data))
	packet[0] = 'E'
	binary.BigEndian.PutUint32(packet[1:5], uint32(4+len(data)))
	copy(packet[5:], data)
	return writeAll(conn, packet)
}

func writeTextResult(conn net.Conn, value string) error {
	// One-column RowDescription (text OID 25), one DataRow, and completion.
	desc := []byte{0, 1, 'r', 'e', 's', 'u', 'l', 't', 0}
	desc = append(desc, make([]byte, 18)...)
	fieldsStart := len(desc) - 18
	binary.BigEndian.PutUint32(desc[fieldsStart+6:fieldsStart+10], 25)
	binary.BigEndian.PutUint16(desc[fieldsStart+16:fieldsStart+18], 0)
	if err := writeRawMessage(conn, 'T', desc); err != nil {
		return err
	}
	row := make([]byte, 2+4+len(value))
	binary.BigEndian.PutUint16(row[:2], 1)
	binary.BigEndian.PutUint32(row[2:6], uint32(len(value)))
	copy(row[6:], value)
	if err := writeRawMessage(conn, 'D', row); err != nil {
		return err
	}
	if err := writeCStringMessage(conn, 'C', "SELECT 1"); err != nil {
		return err
	}
	return writeMessage(conn, 'Z', byte('I'))
}

func writeRawMessage(conn net.Conn, kind byte, payload []byte) error {
	packet := make([]byte, 5+len(payload))
	packet[0] = kind
	binary.BigEndian.PutUint32(packet[1:5], uint32(4+len(payload)))
	copy(packet[5:], payload)
	return writeAll(conn, packet)
}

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

func lookupQuery(results map[string]string, query string) (string, bool) {
	if value, ok := results[query]; ok {
		return value, true
	}
	for key, value := range results {
		if strings.EqualFold(strings.TrimSpace(key), strings.TrimSpace(query)) {
			return value, true
		}
	}
	return "", false
}
