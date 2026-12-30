package proxyv2

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"testing"
)

func TestHeaderIPv4(t *testing.T) {
	h := Header(netip.MustParseAddrPort("192.0.2.7:41000"), netip.MustParseAddrPort("198.51.100.1:25"))
	want := append([]byte("\r\n\r\n\x00\r\nQUIT\n"), 0x21, 0x11, 0, 12, 192, 0, 2, 7, 198, 51, 100, 1, 0xa0, 0x28, 0, 25)
	if !bytes.Equal(h, want) {
		t.Fatalf("header:\n got %x\nwant %x", h, want)
	}
}

func TestHeaderIPv4Mapped(t *testing.T) {
	// A dual-stack listener reports an IPv4 client as ::ffff:a.b.c.d: still TCP over IPv4.
	h := Header(netip.MustParseAddrPort("[::ffff:192.0.2.7]:41000"), netip.MustParseAddrPort("[::ffff:198.51.100.1]:993"))
	if h[13] != 0x11 || len(h) != 16+12 {
		t.Fatalf("a mapped address should be TCP over IPv4: family %#x, %d bytes", h[13], len(h))
	}
}

func TestHeaderIPv6(t *testing.T) {
	src := netip.MustParseAddrPort("[2001:db8::7]:41000")
	dst := netip.MustParseAddrPort("[2001:db8::1]:587")
	h := Header(src, dst)
	if h[12] != 0x21 || h[13] != 0x21 || binary.BigEndian.Uint16(h[14:16]) != 36 || len(h) != 16+36 {
		t.Fatalf("IPv6 header: % x", h[:16])
	}
	s16 := src.Addr().As16()
	if !bytes.Equal(h[16:32], s16[:]) || binary.BigEndian.Uint16(h[48:50]) != 41000 || binary.BigEndian.Uint16(h[50:52]) != 587 {
		t.Fatalf("IPv6 addresses or ports wrong: % x", h[16:])
	}
}
