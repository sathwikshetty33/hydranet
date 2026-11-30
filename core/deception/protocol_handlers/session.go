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
