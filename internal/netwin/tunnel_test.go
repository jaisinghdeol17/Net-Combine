package netwin

import "testing"

func TestTunnelAdapterGUIDDeterministic(t *testing.T) {
	if TunnelAdapterGUID == (struct {
		Data1 uint32
		Data2 uint16
		Data3 uint16
		Data4 [8]byte
	}{}) {
		t.Fatal("TunnelAdapterGUID must not be zero")
	}
	// Version 4 UUID bits + RFC 4122 variant bits ensure valid Windows NetCfg GUID formatting.
	if (TunnelAdapterGUID.Data3>>12)&0xF != 4 {
		t.Fatalf("expected UUIDv4 version nibble in Data3, got 0x%x", TunnelAdapterGUID.Data3)
	}
	if (TunnelAdapterGUID.Data4[0] & 0xC0) != 0x80 {
		t.Fatalf("expected RFC4122 variant bits in Data4[0], got 0x%02x", TunnelAdapterGUID.Data4[0])
	}
}
