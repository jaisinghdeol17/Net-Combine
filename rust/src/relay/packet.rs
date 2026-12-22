//! Reading and building raw IP packets.
use std::collections::HashMap;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddrV4};
use std::time::{Duration, Instant};

pub const ICMP: u8 = 1;
pub const TCP: u8 = 6;
pub const UDP: u8 = 17;
const ICMPV6: u8 = 58;

pub const SYN: u8 = 0x02;
pub const RST: u8 = 0x04;
pub const ACK: u8 = 0x10;

/// One IP packet split into its addresses and contents. Extension headers aren't followed.
#[derive(Debug, Clone, Copy)]
pub struct Packet<'a> {
    pub src: IpAddr,
    pub dst: IpAddr,
    pub proto: u8,
    pub body: &'a [u8],
    /// Identification, byte offset and "more follows" of an IPv4 fragment.
    pub fragment: Option<(u16, usize, bool)>,
}

fn be16(b: &[u8], at: usize) -> u16 {
    u16::from_be_bytes([b[at], b[at + 1]])
}

fn be32(b: &[u8], at: usize) -> u32 {
    u32::from_be_bytes([b[at], b[at + 1], b[at + 2], b[at + 3]])
}

pub fn parse(p: &[u8]) -> Option<Packet<'_>> {
    match p.first()? >> 4 {
        4 if p.len() >= 20 => {
            let head = usize::from(p[0] & 15) * 4;
            let total = usize::from(be16(p, 2));
            if head < 20 || total < head || total > p.len() {
                return None;
            }
            let frag = be16(p, 6);
            let (offset, more) = (usize::from(frag & 0x1fff) * 8, frag & 0x2000 != 0);
            Some(Packet {
                src: Ipv4Addr::from(be32(p, 12)).into(),
                dst: Ipv4Addr::from(be32(p, 16)).into(),
                proto: p[9],
                body: &p[head..total],
                fragment: (offset > 0 || more).then(|| (be16(p, 4), offset, more)),
            })
        }
        6 if p.len() >= 40 => {
            let total = 40 + usize::from(be16(p, 4));
            let addr = |at: usize| -> IpAddr {
                let b: [u8; 16] = p[at..at + 16].try_into().expect("sixteen bytes");
                Ipv6Addr::from(b).into()
            };
            (total <= p.len())
                .then(|| Packet { src: addr(8), dst: addr(24), proto: p[6], body: &p[40..total], fragment: None })
        }
        _ => None,
    }
}

impl<'a> Packet<'a> {
    /// Source and destination of an IPv4 TCP or UDP packet.
    pub fn endpoints(&self) -> Option<(SocketAddrV4, SocketAddrV4)> {
        let (IpAddr::V4(src), IpAddr::V4(dst)) = (self.src, self.dst) else { return None };
        (self.body.len() >= 8)
            .then(|| (SocketAddrV4::new(src, be16(self.body, 0)), SocketAddrV4::new(dst, be16(self.body, 2))))
    }

    /// Sequence number and flags, for a TCP packet.
    pub fn tcp(&self) -> Option<(u32, u8)> {
        (self.proto == TCP && self.body.len() >= 20).then(|| (be32(self.body, 4), self.body[13]))
    }

    /// Contents of a UDP packet.
    pub fn udp_payload(&self) -> Option<&'a [u8]> {
        let len = usize::from(be16(self.body.get(..8)?, 4));
        self.body.get(8..len)
    }
}

fn add(data: &[u8], mut sum: u32) -> u32 {
    let (pairs, rest) = data.as_chunks::<2>();
    for c in pairs {
        sum += u32::from(u16::from_be_bytes(*c));
    }
    if let [last] = rest {
        sum += u32::from(*last) << 8;
    }
    sum
}

fn finish(mut sum: u32) -> [u8; 2] {
    while sum > 0xffff {
        sum = (sum & 0xffff) + (sum >> 16);
    }
    (!(sum as u16)).to_be_bytes()
}

/// Checksum of a transport message, including the addresses it is sent between.
fn transport_sum(src: IpAddr, dst: IpAddr, proto: u8, body: &[u8]) -> [u8; 2] {
    let mut sum = u32::from(proto) + body.len() as u32;
    for ip in [src, dst] {
        sum = match ip {
            IpAddr::V4(a) => add(&a.octets(), sum),
            IpAddr::V6(a) => add(&a.octets(), sum),
        };
    }
    finish(add(body, sum))
}

/// Puts an IP header in front of `body`. `id` and `fragment` only matter for IPv4 fragments.
fn wrap(src: IpAddr, dst: IpAddr, proto: u8, body: &[u8], id: u16, fragment: u16) -> Vec<u8> {
    let mut p = Vec::with_capacity(40 + body.len());
    match (src, dst) {
        (IpAddr::V4(src), IpAddr::V4(dst)) => {
            p.extend([0x45, 0]);
            p.extend((20 + body.len() as u16).to_be_bytes());
            p.extend(id.to_be_bytes());
            p.extend(fragment.to_be_bytes());
            p.extend([64, proto, 0, 0]);
            p.extend(src.octets());
            p.extend(dst.octets());
            let sum = finish(add(&p, 0));
            p[10..12].copy_from_slice(&sum);
        }
        (IpAddr::V6(src), IpAddr::V6(dst)) => {
            p.extend([0x60, 0, 0, 0]);
            p.extend((body.len() as u16).to_be_bytes());
            p.extend([proto, 64]);
            p.extend(src.octets());
            p.extend(dst.octets());
        }
        _ => unreachable!("both addresses come from one packet"),
    }
    p.extend(body);
    p
}

/// A UDP message as one packet, or several if it doesn't fit in `mtu`.
pub fn udp(src: SocketAddrV4, dst: SocketAddrV4, payload: &[u8], mtu: usize, id: u16) -> Vec<Vec<u8>> {
    let (from, to) = (IpAddr::V4(*src.ip()), IpAddr::V4(*dst.ip()));
    let mut body = Vec::with_capacity(8 + payload.len());
    body.extend(src.port().to_be_bytes());
    body.extend(dst.port().to_be_bytes());
    body.extend((8 + payload.len() as u16).to_be_bytes());
    body.extend([0, 0]);
    body.extend(payload);
    let mut sum = transport_sum(from, to, UDP, &body);
    if sum == [0, 0] {
        sum = [0xff, 0xff]; // zero would mean "no checksum"
    }
    body[6..8].copy_from_slice(&sum);
    let room = (mtu - 20) & !7;
    if body.len() <= mtu - 20 {
        return vec![wrap(from, to, UDP, &body, 0, 0x4000)];
    }
    let last = (body.len() - 1) / room;
    body.chunks(room)
        .enumerate()
        .map(|(i, part)| {
            let more = if i < last { 0x2000 } else { 0 };
            wrap(from, to, UDP, part, id, more | (i * room / 8) as u16)
        })
        .collect()
}

/// The answer that makes an app give up on a connection at once instead of waiting: a reset for
/// TCP, "port unreachable" for UDP. This is what moves apps from IPv6 to IPv4 without a delay.
pub fn reject(original: &[u8], p: &Packet) -> Option<Vec<u8>> {
    match p.proto {
        TCP => {
            let (seq, flags) = p.tcp()?;
            if flags & RST != 0 {
                return None;
            }
            let mut t = vec![0; 20];
            t[0..2].copy_from_slice(&p.body[2..4]);
            t[2..4].copy_from_slice(&p.body[0..2]);
            t[12] = 5 << 4;
            if flags & ACK != 0 {
                t[4..8].copy_from_slice(&p.body[8..12]);
                t[13] = RST;
            } else {
                let data = p.body.len().saturating_sub(usize::from(p.body[12] >> 4) * 4) as u32;
                let used = data + u32::from(flags & SYN != 0) + u32::from(flags & 1);
                t[8..12].copy_from_slice(&seq.wrapping_add(used).to_be_bytes());
                t[13] = RST | ACK;
            }
            let sum = transport_sum(p.dst, p.src, TCP, &t);
            t[16..18].copy_from_slice(&sum);
            Some(wrap(p.dst, p.src, TCP, &t, 0, 0x4000))
        }
        UDP => {
            let (proto, kind, keep) = if p.src.is_ipv4() { (ICMP, [3, 3], 548) } else { (ICMPV6, [1, 4], 1232) };
            let mut m = vec![kind[0], kind[1], 0, 0, 0, 0, 0, 0];
            m.extend(&original[..original.len().min(keep)]);
            let sum = if proto == ICMP { finish(add(&m, 0)) } else { transport_sum(p.dst, p.src, ICMPV6, &m) };
            m[2..4].copy_from_slice(&sum);
            Some(wrap(p.dst, p.src, proto, &m, 0, 0))
        }
        _ => None,
    }
}

/// Answers a ping.
pub fn echo_reply(p: &Packet) -> Option<Vec<u8>> {
    if p.proto != ICMP || p.body.len() < 8 || p.body[0] != 8 || p.fragment.is_some() {
        return None;
    }
    let mut m = p.body.to_vec();
    m[0] = 0;
    m[2..4].fill(0);
    let sum = finish(add(&m, 0));
    m[2..4].copy_from_slice(&sum);
    Some(wrap(p.dst, p.src, ICMP, &m, 0, 0))
}

type FragmentKey = (IpAddr, IpAddr, u8, u16);

struct Partial {
    parts: Vec<(usize, Vec<u8>)>,
    total: Option<usize>,
    since: Instant,
}

/// Puts fragmented IPv4 packets back together.
#[derive(Default)]
pub struct Reassembler(HashMap<FragmentKey, Partial>);

impl Reassembler {
    const MAX_PACKETS: usize = 64;
    const MAX_WAIT: Duration = Duration::from_secs(10);

    /// Adds a fragment. Returns the whole contents once every part has arrived.
    pub fn add(&mut self, p: &Packet) -> Option<Vec<u8>> {
        let (id, offset, more) = p.fragment?;
        let key = (p.src, p.dst, p.proto, id);
        if self.0.len() >= Self::MAX_PACKETS && !self.0.contains_key(&key) {
            self.0.retain(|_, v| v.since.elapsed() < Self::MAX_WAIT);
            if self.0.len() >= Self::MAX_PACKETS {
                return None;
            }
        }
        if offset + p.body.len() > 0xffff || p.body.is_empty() {
            self.0.remove(&key);
            return None;
        }
        let partial =
            self.0.entry(key).or_insert_with(|| Partial { parts: Vec::new(), total: None, since: Instant::now() });
        if partial.parts.iter().all(|(o, _)| *o != offset) {
            partial.parts.push((offset, p.body.to_vec()));
            partial.parts.sort_by_key(|(o, _)| *o);
        }
        if !more {
            partial.total = Some(offset + p.body.len());
        }
        let mut end = 0;
        for (o, b) in &partial.parts {
            if *o != end {
                return None; // a gap, or an overlap that never belongs in honest traffic
            }
            end += b.len();
        }
        if partial.total != Some(end) {
            return None;
        }
        self.0.remove(&key).map(|v| v.parts.into_iter().flat_map(|(_, b)| b).collect())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn at(s: &str) -> SocketAddrV4 {
        s.parse().unwrap()
    }

    /// A correct message sums to zero together with its checksum.
    fn valid(p: &[u8]) -> bool {
        let q = parse(p).unwrap();
        let header = !q.src.is_ipv4() || finish(add(&p[..20], 0)) == [0, 0];
        let body = if q.proto == ICMP {
            finish(add(q.body, 0))
        } else {
            transport_sum(q.src, q.dst, q.proto, q.body)
        };
        header && body == [0, 0]
    }

    #[test]
    fn udp_packets_are_well_formed() {
        for payload in [&b""[..], b"odd", b"even"] {
            let p = udp(at("1.1.1.1:53"), at("10.254.0.1:5000"), payload, 1500, 1);
            assert_eq!(p.len(), 1);
            assert!(valid(&p[0]));
            let q = parse(&p[0]).unwrap();
            assert_eq!(q.endpoints().unwrap(), (at("1.1.1.1:53"), at("10.254.0.1:5000")));
            assert_eq!(q.udp_payload().unwrap(), payload);
        }
    }

    #[test]
    fn large_udp_survives_fragmenting_in_any_order() {
        let payload: Vec<u8> = (0..5000u32).map(|i| i as u8).collect();
        let mut parts = udp(at("9.9.9.9:1"), at("10.254.0.1:2"), &payload, 1500, 7);
        assert_eq!(parts.len(), 4);
        assert!(parts.iter().all(|p| p.len() <= 1500));
        parts.reverse();
        let mut r = Reassembler::default();
        let whole = parts.iter().filter_map(|p| r.add(&parse(p).unwrap())).collect::<Vec<_>>();
        assert_eq!(whole.len(), 1);
        assert_eq!(&whole[0][8..], &payload);
        assert!(r.0.is_empty());
    }

    #[test]
    fn refusals_are_well_formed_for_both_ip_versions() {
        let mut syn = vec![0; 20];
        syn[..4].copy_from_slice(&[0x13, 0x88, 1, 0xbb]);
        syn[4..8].copy_from_slice(&41u32.to_be_bytes());
        syn[12] = 5 << 4;
        syn[13] = SYN;
        let v6: (IpAddr, IpAddr) = ("fe80::1".parse().unwrap(), "2606:4700::1111".parse().unwrap());
        let v4: (IpAddr, IpAddr) = ("10.254.0.1".parse().unwrap(), "1.1.1.1".parse().unwrap());
        for (src, dst) in [v6, v4] {
            let p = wrap(src, dst, TCP, &syn, 0, 0);
            let r = reject(&p, &parse(&p).unwrap()).unwrap();
            assert!(valid(&r));
            let q = parse(&r).unwrap();
            assert_eq!((q.src, q.dst), (dst, src));
            assert_eq!(q.tcp().unwrap().1, RST | ACK);
            assert_eq!(be32(q.body, 8), 42);

            let p = wrap(src, dst, UDP, &[0, 1, 0, 2, 0, 8, 0, 0], 0, 0);
            assert!(valid(&reject(&p, &parse(&p).unwrap()).unwrap()));
        }
    }

    #[test]
    fn a_reset_is_never_answered() {
        let mut t = vec![0; 20];
        t[12] = 5 << 4;
        t[13] = RST;
        let p = wrap("10.0.0.1".parse().unwrap(), "1.1.1.1".parse().unwrap(), TCP, &t, 0, 0);
        assert!(reject(&p, &parse(&p).unwrap()).is_none());
    }

    #[test]
    fn pings_are_answered() {
        let p = wrap("10.0.0.1".parse().unwrap(), "1.1.1.1".parse().unwrap(), ICMP, &[8, 0, 9, 9, 0, 1, 0, 2, 5], 0, 0);
        assert!(valid(&echo_reply(&parse(&p).unwrap()).unwrap()));
    }

    #[test]
    fn garbage_never_panics() {
        let mut x = 12345u32;
        for n in 0..20_000 {
            let mut p: Vec<u8> = (0..n % 90)
                .map(|_| {
                    x = x.wrapping_mul(1_103_515_245).wrapping_add(12345);
                    (x >> 16) as u8
                })
                .collect();
            if let Some(b) = p.first_mut() {
                *b = if n % 2 == 0 { 0x45 } else { 0x60 };
            }
            if p.len() > 3 && n % 3 == 0 {
                let len = (p.len() as u16).to_be_bytes();
                p[2..4].copy_from_slice(&len);
            }
            if let Some(q) = parse(&p) {
                let _ = (q.endpoints(), q.tcp(), reject(&p, &q), echo_reply(&q), Reassembler::default().add(&q));
                if q.proto == UDP {
                    let _ = q.udp_payload();
                }
            }
        }
    }
}
