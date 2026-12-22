//! Checks that a link reaches the internet and how fast it is.
use crate::model::AdapterInfo;
use crate::win::socket::connect_tcp;
use std::net::{Ipv4Addr, SocketAddr, SocketAddrV4};
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, Ordering::Relaxed};
use std::time::Duration;
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::task::JoinSet;
use tokio::time::{Instant, sleep_until, timeout_at};

const PROBE_TARGETS: [Ipv4Addr; 3] =
    [Ipv4Addr::new(1, 1, 1, 1), Ipv4Addr::new(8, 8, 8, 8), Ipv4Addr::new(9, 9, 9, 9)];
const PROBE_TIMEOUT: Duration = Duration::from_millis(1800);

// Phone links have long round trips and speed up slowly: one that settled at 74-96 Mbps showed
// only 4-26 in its first 1.6 seconds. Three streams over about 3 seconds, scored by the best
// one-second stretch, show what a link can really carry.
const STREAMS: u64 = 3;
const DURATION: Duration = Duration::from_millis(3200);
const SAMPLE_EVERY: Duration = Duration::from_millis(100);
const WINDOW: Duration = Duration::from_secs(1);
/// Data limit per stream. Phones get less, as mobile data is often limited.
const STREAM_BYTES: u64 = 12 << 20;
const STREAM_BYTES_PHONE: u64 = 5 << 20;
const MIN_BYTES: u64 = 64 * 1024;

/// Milliseconds to the nearest of three well-known servers, or why none answered.
pub async fn probe(link: &AdapterInfo) -> Result<u32, &'static str> {
    if !link.usable() {
        return Err("Adapter disconnected");
    }
    let mut set = JoinSet::new();
    for ip in PROBE_TARGETS {
        let link = link.clone();
        set.spawn(async move {
            let t = Instant::now();
            connect_tcp(&link, SocketAddrV4::new(ip, 443), PROBE_TIMEOUT).await.ok().map(|_| t.elapsed())
        });
    }
    // The first answer is also the fastest.
    while let Some(r) = set.join_next().await {
        if let Ok(Some(d)) = r {
            return Ok(d.as_millis() as u32);
        }
    }
    Err("No internet reachability")
}

/// Whether a link is a phone sharing its mobile data over USB.
fn is_phone(link: &AdapterInfo) -> bool {
    let d = link.description.to_lowercase();
    link.kind == crate::model::AdapterKind::Cellular || ["ndis", "apple mobile"].iter().any(|k| d.contains(k))
}

/// Download speed of a link in Mbps, or `None` if it couldn't be measured.
pub async fn speed(link: &AdapterInfo) -> Option<f64> {
    let cap = if is_phone(link) { STREAM_BYTES_PHONE } else { STREAM_BYTES };
    let sources = [
        ("speed.cloudflare.com", format!("/__down?bytes={cap}"), String::new()),
        ("dl.google.com", "/go/go1.24.0.windows-amd64.zip".into(), format!("Range: bytes=0-{}\r\n", cap - 1)),
    ];
    for (host, path, range) in sources {
        let request = format!(
            "GET {path} HTTP/1.1\r\nHost: {host}\r\nUser-Agent: NetCombine\r\nAccept: */*\r\n{range}Connection: close\r\n\r\n"
        );
        if let Some(mbps) = measure(link, host, request, cap).await {
            return Some(mbps);
        }
    }
    None
}

async fn measure(link: &AdapterInfo, host: &'static str, request: String, cap: u64) -> Option<f64> {
    let start = Instant::now();
    let end = start + DURATION;
    let addr = timeout_at(end, tokio::net::lookup_host((host, 443)))
        .await
        .ok()?
        .ok()?
        .find_map(|a| if let SocketAddr::V4(a) = a { Some(a) } else { None })?;
    let total = Arc::new(AtomicU64::new(0));
    let request: Arc<str> = request.into();
    let mut streams = JoinSet::new();
    for _ in 0..STREAMS {
        let (link, total, request) = (link.clone(), total.clone(), request.clone());
        streams.spawn(async move {
            let _ = timeout_at(end, download(&link, addr, host, &request, &total, cap)).await;
        });
    }
    let mut samples = vec![(Duration::ZERO, 0)];
    let mut next = start;
    while !streams.is_empty() {
        next += SAMPLE_EVERY;
        tokio::select! {
            _ = streams.join_next() => {}
            () = sleep_until(next) => {}
        }
        samples.push((start.elapsed(), total.load(Relaxed)));
    }
    rate(&samples)
}

async fn download(
    link: &AdapterInfo,
    addr: SocketAddrV4,
    host: &str,
    request: &str,
    total: &AtomicU64,
    cap: u64,
) -> Result<(), Box<dyn std::error::Error + Send + Sync>> {
    let tcp = connect_tcp(link, addr, PROBE_TIMEOUT).await.map_err(|e| e.source)?;
    let tls = tokio_native_tls::TlsConnector::from(native_tls::TlsConnector::new()?);
    let mut s = tls.connect(host, tcp).await?;
    s.write_all(request.as_bytes()).await?;
    let mut buf = vec![0; 64 * 1024];
    let (mut head, mut got) = (Vec::new(), 0);
    let body = loop {
        let n = s.read(&mut buf).await?;
        head.extend_from_slice(&buf[..n]);
        if n == 0 || head.len() > 64 * 1024 {
            return Err("no answer".into());
        }
        if let Some(at) = head.windows(4).position(|w| w == b"\r\n\r\n") {
            break head.len() - at - 4;
        }
    };
    if !matches!(head.get(9..12), Some(b"200" | b"206")) {
        return Err("refused".into());
    }
    let mut n = body;
    while n > 0 || got == 0 {
        got += n as u64;
        total.fetch_add(n as u64, Relaxed);
        if got >= cap {
            break;
        }
        n = s.read(&mut buf).await?;
        if n == 0 {
            break;
        }
    }
    Ok(())
}

/// Best one-second stretch after data began to flow, which skips connecting and speeding up.
/// Links too slow or short-lived for that get their plain average.
fn rate(samples: &[(Duration, u64)]) -> Option<f64> {
    let mbps = |bytes: u64, over: Duration| bytes as f64 * 8e-6 / over.as_secs_f64();
    let first = samples.iter().position(|s| s.1 > 0)?;
    let flowing = &samples[first..];
    let best = flowing
        .iter()
        .enumerate()
        .filter_map(|(i, a)| {
            let b = flowing[i..].iter().find(|b| b.0 - a.0 >= WINDOW)?;
            (b.1 - a.1 >= MIN_BYTES).then(|| mbps(b.1 - a.1, b.0 - a.0))
        })
        .fold(0.0, f64::max);
    if best > 0.0 {
        return Some(best);
    }
    let last = samples.last()?;
    (last.1 >= MIN_BYTES && last.0 >= Duration::from_millis(50)).then(|| mbps(last.1, last.0))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn every_100_ms(bytes: impl Iterator<Item = u64>) -> Vec<(Duration, u64)> {
        let mut sum = 0;
        bytes
            .enumerate()
            .map(|(i, b)| {
                sum += b;
                (SAMPLE_EVERY * i as u32, sum)
            })
            .collect()
    }

    #[test]
    fn a_slow_start_does_not_lower_the_result() {
        // One second of nothing, one of ramping up, then 80 Mbps.
        let s = every_100_ms((0..32).map(|i| match i {
            0..10 => 0,
            10..20 => 100_000,
            _ => 1_000_000,
        }));
        assert!((rate(&s).unwrap() - 80.0).abs() < 1.0);
    }

    #[test]
    fn short_and_empty_tests_are_handled() {
        assert_eq!(rate(&every_100_ms([0; 30].into_iter())), None);
        assert_eq!(rate(&every_100_ms([0, 0, 1000].into_iter())), None);
        // 5 MB within half a second: too short for a full stretch, so the average counts.
        let s = every_100_ms([0, 1_000_000, 1_000_000, 1_000_000, 1_000_000, 1_000_000].into_iter());
        assert!((rate(&s).unwrap() - 80.0).abs() < 1.0);
    }

    /// `cargo test --release real_links -- --ignored --nocapture`
    #[tokio::test]
    #[ignore = "uses the internet"]
    async fn real_links() {
        for link in crate::win::adapters::list().unwrap().into_iter().filter(AdapterInfo::usable) {
            let (p, s) = (probe(&link).await, speed(&link).await);
            println!("{} ({}): {p:?} ms, {s:?} Mbps", link.name, link.description);
        }
    }
}
