// Package proxyv2 writes the PROXY protocol's version 2 header: the few bytes
// a proxy puts at the start of a connection to say who the client is. The
// gate writes it to mail's ports and to a forward's target, and a tunnel's
// agent writes it to a target whose entry asks for it.
package proxyv2

import (
	"encoding/binary"
	"net/netip"
)

// Signature opens every PROXY protocol v2 header.
var Signature = []byte("\r\n\r\n\x00\r\nQUIT\n")

// Header is the PROXY protocol v2 header for a TCP connection from src to
// dst: version 2, command PROXY, over TCP, IPv4 when both ends are, else IPv6.
func Header(src, dst netip.AddrPort) []byte {
	s, d := src.Addr().Unmap(), dst.Addr().Unmap()
	h := make([]byte, 0, 16+36)
	h = append(h, Signature...)
	h = append(h, 0x21) // version 2, PROXY
	if s.Is4() && d.Is4() {
		h = append(h, 0x11, 0, 12) // TCP over IPv4, 12 bytes of addresses
		s4, d4 := s.As4(), d.As4()
		h = append(h, s4[:]...)
		h = append(h, d4[:]...)
	} else {
		h = append(h, 0x21, 0, 36) // TCP over IPv6, 36 bytes of addresses
		s16, d16 := src.Addr().As16(), dst.Addr().As16()
		h = append(h, s16[:]...)
		h = append(h, d16[:]...)
	}
	h = binary.BigEndian.AppendUint16(h, src.Port())
	h = binary.BigEndian.AppendUint16(h, dst.Port())
	return h
}
