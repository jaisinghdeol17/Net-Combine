package dnscache

import (
	"encoding/binary"
	"strings"
	"sync"
	"time"
)

const (
	maxEntries = 2048
	minTTL     = 30 * time.Second
	maxTTL     = 600 * time.Second
)

type cacheKey struct {
	qname  string
	qtype  uint16
	qclass uint16
}

type cacheEntry struct {
	resp      []byte
	expiresAt time.Time
}

// Cache is a lightweight thread-safe in-memory DNS response cache.
type Cache struct {
	mu      sync.RWMutex
	entries map[cacheKey]cacheEntry
}

// New creates a new DNS response cache.
func New() *Cache {
	return &Cache{
		entries: make(map[cacheKey]cacheEntry, 256),
	}
}

// Clear removes all cached DNS entries (e.g. when upstream DNS servers change).
func (c *Cache) Clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

// Lookup returns a cached DNS reply with the query's transaction ID stamped in, if valid.
func (c *Cache) Lookup(query []byte) ([]byte, bool) {
	key, txid, ok := parseQueryKey(query)
	if !ok {
		return nil, false
	}

	c.mu.RLock()
	ent, found := c.entries[key]
	c.mu.RUnlock()
	if !found || time.Now().After(ent.expiresAt) {
		return nil, false
	}

	out := make([]byte, len(ent.resp))
	copy(out, ent.resp)
	binary.BigEndian.PutUint16(out[0:2], txid)
	return out, true
}

// Store caches a valid DNS response packet directly using its echoed question section.
func (c *Cache) Store(resp []byte) {
	if len(resp) < 17 {
		return
	}
	flags := binary.BigEndian.Uint16(resp[2:4])
	isResp := (flags & 0x8000) != 0
	rcode := flags & 0x000F
	qdcount := binary.BigEndian.Uint16(resp[4:6])
	ancount := binary.BigEndian.Uint16(resp[6:8])
	if !isResp || rcode != 0 || qdcount != 1 || ancount == 0 {
		return
	}

	key, _, ok := parsePacketKey(resp, true)
	if !ok {
		return
	}

	ttl := extractMinTTL(resp)
	if ttl < minTTL {
		ttl = minTTL
	} else if ttl > maxTTL {
		ttl = maxTTL
	}

	stored := make([]byte, len(resp))
	copy(stored, resp)

	c.mu.Lock()
	if len(c.entries) >= maxEntries {
		now := time.Now()
		for k, v := range c.entries {
			if now.After(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= maxEntries {
			// Evict arbitrary entries to keep memory bounded
			removed := 0
			for k := range c.entries {
				delete(c.entries, k)
				removed++
				if removed >= maxEntries/4 {
					break
				}
			}
		}
	}
	c.entries[key] = cacheEntry{
		resp:      stored,
		expiresAt: time.Now().Add(ttl),
	}
	c.mu.Unlock()
}

func parseQueryKey(pkt []byte) (cacheKey, uint16, bool) {
	return parsePacketKey(pkt, false)
}

func parsePacketKey(pkt []byte, expectResp bool) (cacheKey, uint16, bool) {
	if len(pkt) < 17 {
		return cacheKey{}, 0, false
	}
	flags := binary.BigEndian.Uint16(pkt[2:4])
	isResp := (flags & 0x8000) != 0
	if isResp != expectResp {
		return cacheKey{}, 0, false
	}
	qdcount := binary.BigEndian.Uint16(pkt[4:6])
	if qdcount != 1 {
		return cacheKey{}, 0, false
	}
	txid := binary.BigEndian.Uint16(pkt[0:2])

	name, nextOff, ok := readName(pkt, 12)
	if !ok || nextOff+4 > len(pkt) {
		return cacheKey{}, 0, false
	}
	qtype := binary.BigEndian.Uint16(pkt[nextOff : nextOff+2])
	qclass := binary.BigEndian.Uint16(pkt[nextOff+2 : nextOff+4])
	return cacheKey{
		qname:  strings.ToLower(name),
		qtype:  qtype,
		qclass: qclass,
	}, txid, true
}

func readName(pkt []byte, off int) (string, int, bool) {
	var sb strings.Builder
	cur := off
	jumped := false
	endOff := 0

	for steps := 0; steps < 128; steps++ {
		if cur >= len(pkt) {
			return "", 0, false
		}
		l := int(pkt[cur])
		if l == 0 {
			if !jumped {
				endOff = cur + 1
			}
			return sb.String(), endOff, true
		}
		if l&0xC0 == 0xC0 {
			if cur+1 >= len(pkt) {
				return "", 0, false
			}
			ptr := int(binary.BigEndian.Uint16(pkt[cur:cur+2]) & 0x3FFF)
			if !jumped {
				endOff = cur + 2
				jumped = true
			}
			cur = ptr
			continue
		}
		if l&0xC0 != 0 {
			return "", 0, false
		}
		cur++
		if cur+l > len(pkt) {
			return "", 0, false
		}
		if sb.Len() > 0 {
			sb.WriteByte('.')
		}
		sb.Write(pkt[cur : cur+l])
		cur += l
	}
	return "", 0, false
}

func extractMinTTL(pkt []byte) time.Duration {
	if len(pkt) < 12 {
		return minTTL
	}
	qdcount := int(binary.BigEndian.Uint16(pkt[4:6]))
	ancount := int(binary.BigEndian.Uint16(pkt[6:8]))

	off := 12
	for i := 0; i < qdcount; i++ {
		_, next, ok := readName(pkt, off)
		if !ok || next+4 > len(pkt) {
			return minTTL
		}
		off = next + 4
	}

	best := maxTTL
	found := false
	for i := 0; i < ancount; i++ {
		_, next, ok := readName(pkt, off)
		if !ok || next+10 > len(pkt) {
			break
		}
		ttlSec := binary.BigEndian.Uint32(pkt[next+4 : next+8])
		rdlen := int(binary.BigEndian.Uint16(pkt[next+8 : next+10]))
		off = next + 10 + rdlen
		if off > len(pkt) {
			break
		}
		d := time.Duration(ttlSec) * time.Second
		if !found || d < best {
			best = d
			found = true
		}
	}
	if !found {
		return minTTL
	}
	return best
}
