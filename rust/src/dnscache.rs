//! Small in-memory DNS answer cache that respects record lifetimes.
use std::collections::HashMap;
use std::sync::RwLock;
use std::time::{Duration, Instant};

const MAX_ENTRIES: usize = 2048;
const MIN_TTL: Duration = Duration::from_secs(30);
const MAX_TTL: Duration = Duration::from_secs(600);

#[derive(Clone, PartialEq, Eq, Hash)]
struct Key {
    name: Vec<u8>,
    qtype: u16,
    qclass: u16,
}

struct Entry {
    resp: Vec<u8>,
    expires: Instant,
}

#[derive(Default)]
pub struct Cache {
    entries: RwLock<HashMap<Key, Entry>>,
}

impl Cache {
    pub fn new() -> Self {
        Self::default()
    }

    pub fn clear(&self) {
        self.entries.write().unwrap().clear();
    }

    /// Returns a cached reply carrying the query's transaction ID.
    pub fn lookup(&self, query: &[u8]) -> Option<Vec<u8>> {
        let key = parse_key(query, false)?;
        let entries = self.entries.read().unwrap();
        let ent = entries.get(&key).filter(|e| Instant::now() <= e.expires)?;
        let mut out = ent.resp.clone();
        out[..2].copy_from_slice(&query[..2]);
        Some(out)
    }

    /// Caches a successful reply that has at least one answer.
    pub fn store(&self, resp: &[u8]) {
        let Some(key) = parse_key(resp, true) else { return };
        let truncated = resp[2] & 0x02 != 0;
        let rcode = resp[3] & 0x0F;
        if rcode != 0 || truncated || u16_at(resp, 6) == Some(0) {
            return;
        }
        let now = Instant::now();
        let expires = now + min_ttl(resp).clamp(MIN_TTL, MAX_TTL);

        let mut entries = self.entries.write().unwrap();
        if entries.len() >= MAX_ENTRIES {
            entries.retain(|_, e| now <= e.expires);
            if entries.len() >= MAX_ENTRIES {
                let drop: Vec<Key> = entries.keys().take(MAX_ENTRIES / 4).cloned().collect();
                for k in drop {
                    entries.remove(&k);
                }
            }
        }
        entries.insert(key, Entry { resp: resp.to_vec(), expires });
    }
}

fn u16_at(p: &[u8], off: usize) -> Option<u16> {
    Some(u16::from_be_bytes(p.get(off..off + 2)?.try_into().ok()?))
}

fn parse_key(pkt: &[u8], want_response: bool) -> Option<Key> {
    if pkt.len() < 17 || (pkt[2] & 0x80 != 0) != want_response || u16_at(pkt, 4)? != 1 {
        return None;
    }
    let (name, next) = read_name(pkt, 12)?;
    Some(Key { name, qtype: u16_at(pkt, next)?, qclass: u16_at(pkt, next + 2)? })
}

/// Reads a (possibly compressed) name, returning it in lower case with length prefixes kept,
/// and the offset just after it.
fn read_name(pkt: &[u8], off: usize) -> Option<(Vec<u8>, usize)> {
    let mut name = Vec::new();
    let mut cur = off;
    let mut end = None;
    for _ in 0..128 {
        let len = *pkt.get(cur)? as usize;
        match len & 0xC0 {
            0 if len == 0 => return Some((name, end.unwrap_or(cur + 1))),
            0 => {
                name.push(len as u8);
                name.extend(pkt.get(cur + 1..cur + 1 + len)?.iter().map(u8::to_ascii_lowercase));
                cur += 1 + len;
            }
            0xC0 => {
                let ptr = (u16_at(pkt, cur)? & 0x3FFF) as usize;
                end.get_or_insert(cur + 2);
                cur = ptr;
            }
            _ => return None,
        }
    }
    None
}

fn min_ttl(pkt: &[u8]) -> Duration {
    fn inner(pkt: &[u8]) -> Option<u32> {
        let mut off = 12;
        for _ in 0..u16_at(pkt, 4)? {
            off = read_name(pkt, off)?.1 + 4;
        }
        let mut best = None;
        for _ in 0..u16_at(pkt, 6)? {
            let Some((_, next)) = read_name(pkt, off) else { break };
            let Some(hdr) = pkt.get(next..next + 10) else { break };
            let ttl = u32::from_be_bytes([hdr[4], hdr[5], hdr[6], hdr[7]]);
            off = next + 10 + u16::from_be_bytes([hdr[8], hdr[9]]) as usize;
            if off > pkt.len() {
                break;
            }
            best = Some(best.map_or(ttl, |b: u32| b.min(ttl)));
        }
        best
    }
    inner(pkt).map_or(MIN_TTL, |s| Duration::from_secs(s.into()))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn query(id: u16, host: &str) -> Vec<u8> {
        let mut p = id.to_be_bytes().to_vec();
        p.extend([1, 0, 0, 1, 0, 0, 0, 0, 0, 0]);
        for l in host.split('.') {
            p.push(l.len() as u8);
            p.extend(l.as_bytes());
        }
        p.extend([0, 0, 1, 0, 1]);
        p
    }

    fn answer(host: &str, ttl: u32) -> Vec<u8> {
        let mut p = query(7, host);
        p[2] = 0x81;
        p[3] = 0x80;
        p[7] = 1;
        p.extend([0xC0, 12, 0, 1, 0, 1]);
        p.extend(ttl.to_be_bytes());
        p.extend([0, 4, 93, 184, 216, 34]);
        p
    }

    #[test]
    fn hit_uses_the_new_id_and_ignores_case() {
        let c = Cache::new();
        c.store(&answer("example.com", 300));
        let got = c.lookup(&query(0xBEEF, "EXAMPLE.com")).expect("cached");
        assert_eq!(got[..2], [0xBE, 0xEF]);
        assert_eq!(got[2..], answer("example.com", 300)[2..]);
        assert!(c.lookup(&query(1, "other.com")).is_none());
        c.clear();
        assert!(c.lookup(&query(1, "example.com")).is_none());
    }

    #[test]
    fn failures_and_truncated_answers_are_not_cached() {
        let c = Cache::new();
        let mut bad = answer("example.com", 300);
        bad[3] |= 3; // NXDOMAIN
        c.store(&bad);
        let mut cut = answer("example.com", 300);
        cut[2] |= 2; // TC
        c.store(&cut);
        assert!(c.lookup(&query(1, "example.com")).is_none());
    }

    #[test]
    fn lifetime_is_the_shortest_answer() {
        assert_eq!(min_ttl(&answer("a.b", 45)), Duration::from_secs(45));
    }

    #[test]
    fn stays_bounded() {
        let c = Cache::new();
        for i in 0..MAX_ENTRIES + 500 {
            c.store(&answer(&format!("h{i}.com"), 300));
        }
        assert!(c.entries.read().unwrap().len() <= MAX_ENTRIES);
    }

    #[test]
    fn garbage_never_panics() {
        let c = Cache::new();
        let full = answer("example.com", 60);
        for n in 0..full.len() {
            c.store(&full[..n]);
            c.lookup(&full[..n]);
        }
        let mut looping = query(1, "a.b");
        looping[12] = 0xC0;
        looping[13] = 12;
        assert!(c.lookup(&looping).is_none());
    }
}
