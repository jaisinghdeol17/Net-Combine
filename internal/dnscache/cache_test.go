package dnscache

import (
	"encoding/binary"
	"testing"
)

func buildTestQuery(txid uint16, name string) []byte {
	pkt := make([]byte, 12, 64)
	binary.BigEndian.PutUint16(pkt[0:2], txid)
	binary.BigEndian.PutUint16(pkt[2:4], 0x0100)
	binary.BigEndian.PutUint16(pkt[4:6], 1)
	start := 0
	for i := 0; i <= len(name); i++ {
		if i == len(name) || name[i] == '.' {
			pkt = append(pkt, byte(i-start))
			pkt = append(pkt, name[start:i]...)
			start = i + 1
		}
	}
	pkt = append(pkt, 0, 0, 1, 0, 1) // root, A, IN
	return pkt
}

func TestCacheStoreAndLookupTXIDRewrite(t *testing.T) {
	c := New()
	q1 := buildTestQuery(0x1234, "example.com")

	// Build matching synthetic A response with TTL=120s
	resp := append([]byte(nil), q1...)
	binary.BigEndian.PutUint16(resp[2:4], 0x8180) // QR=1, RCODE=0
	binary.BigEndian.PutUint16(resp[6:8], 1)      // ANCOUNT=1
	// Pointer to name at offset 12 (0xC00C), TYPE A, CLASS IN, TTL 120, RDLEN 4, IP 93.184.216.34
	resp = append(resp, 0xC0, 0x0C, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x78, 0x00, 0x04, 93, 184, 216, 34)

	c.Store(resp)

	// Query with a DIFFERENT TXID should hit cache and rewrite TXID!
	q2 := buildTestQuery(0xABCD, "EXAMPLE.COM")
	hit, ok := c.Lookup(q2)
	if !ok {
		t.Fatalf("expected cache hit")
	}
	if got := binary.BigEndian.Uint16(hit[0:2]); got != 0xABCD {
		t.Fatalf("expected rewritten TXID 0xABCD, got 0x%04X", got)
	}

	c.Clear()
	if _, ok := c.Lookup(q2); ok {
		t.Fatalf("expected cache miss after Clear")
	}
}
