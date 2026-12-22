//! Name lookups: answered from memory, or by whichever link replies first.
use super::Relay;
use crate::model::AdapterInfo;
use crate::win::socket::connect_udp;
use std::net::{Ipv4Addr, SocketAddrV4};
use std::sync::Arc;
use std::time::Duration;
use tokio::task::JoinSet;

/// How long one link gets before the next is asked as well.
const HEDGE: Duration = Duration::from_millis(200);
const TIMEOUT: Duration = Duration::from_millis(1800);
const FALLBACK: Ipv4Addr = Ipv4Addr::new(1, 1, 1, 1);

pub(super) async fn answer(relay: Arc<Relay>, src: SocketAddrV4, dst: SocketAddrV4, query: Box<[u8]>) {
    if let Some(hit) = relay.parts.dns_cache.lookup(&query) {
        return relay.send_udp(dst, src, &hit);
    }
    let mut links = relay.parts.balancer.candidates();
    links.truncate(3);
    // A home router's address only exists on its own link, so ask a public server instead.
    let server = if dst.ip().is_private() { FALLBACK } else { *dst.ip() };
    let to = SocketAddrV4::new(server, 53);
    if let Some(reply) = resolve(&relay, links, to, query.into()).await {
        relay.parts.dns_cache.store(&reply);
        relay.send_udp(dst, src, &reply);
    }
}

async fn resolve(relay: &Relay, links: Vec<AdapterInfo>, to: SocketAddrV4, query: Arc<[u8]>) -> Option<Vec<u8>> {
    let mut links = links.into_iter();
    // Dropping the set cancels the slower attempts.
    let mut asked = JoinSet::new();
    let ask = |set: &mut JoinSet<_>, link: AdapterInfo| {
        let query = query.clone();
        set.spawn(async move {
            let r = ask_one(&link, to, &query).await;
            (link.if_index, r)
        });
    };
    ask(&mut asked, links.next()?);
    loop {
        tokio::select! {
            done = asked.join_next() => match done {
                Some(Ok((_, Ok(reply)))) => return Some(reply),
                Some(Ok((index, Err((why, gone))))) => {
                    relay.parts.balancer.dial_failed(index, &why, gone);
                    if let Some(l) = links.next() {
                        ask(&mut asked, l);
                    }
                }
                Some(Err(_)) => {}
                None => return None,
            },
            () = tokio::time::sleep(HEDGE), if links.len() > 0 => {
                if let Some(l) = links.next() {
                    ask(&mut asked, l);
                }
            }
        }
    }
}

async fn ask_one(link: &AdapterInfo, to: SocketAddrV4, query: &[u8]) -> Result<Vec<u8>, (String, bool)> {
    let work = async {
        let s = connect_udp(link, to).await.map_err(|e| (e.to_string(), e.address_gone))?;
        s.send(query).await.map_err(|e| (e.to_string(), false))?;
        let mut buf = vec![0; 65_536];
        loop {
            let n = s.recv(&mut buf).await.map_err(|e| (e.to_string(), false))?;
            // Only this question's answer counts.
            if n >= 12 && query.len() >= 2 && buf[..2] == query[..2] {
                buf.truncate(n);
                return Ok(buf);
            }
        }
    };
    tokio::time::timeout(TIMEOUT, work).await.unwrap_or_else(|_| Err(("DNS upstream timeout".into(), false)))
}
