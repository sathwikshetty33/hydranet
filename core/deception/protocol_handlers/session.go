package protocolhandler

import "net"

type Destination struct {
	IP       net.IP
	Port     uint16
	Protocol string
}

type StreamSession struct {
	Conn        net.Conn
	Source      net.Addr
	Destination Destination
}

type DatagramSession struct {
	Conn        *net.UDPConn
	Source      net.Addr
	Destination Destination
}

// ServiceProfile describes one configured synthetic service.
type ServiceProfile struct {
	Name         string
	Protocol     string
	Destinations []Destination
	HTTP         HTTPResponseProfile
	Redis        RedisResponseProfile
	PostgreSQL   PostgreSQLResponseProfile
}

type HTTPResponseProfile struct {
	StatusCode int
	Headers    map[string]string
	Body       []byte
}

type RedisResponseProfile struct {
	Info        string
	Values      map[string]string
	Config      map[string]string
	CommandList []string
}

type PostgreSQLResponseProfile struct {
	Username         string
	Database         string
	AuthenticationOK bool
	ServerVersion    string
	QueryResults     map[string]string
}
