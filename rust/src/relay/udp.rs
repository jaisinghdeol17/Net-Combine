//! One UDP conversation (video calls, games, HTTP/3).
use super::{Dialed, FlowGuard, Relay};
use crate::apps::Proto;
use crate::win::socket::connect_udp;
use std::io::ErrorKind::{ConnectionReset, WouldBlock};
use std::net::SocketAddrV4;
use std::sync::Arc;
use std::time::Duration;
use tokio::sync::mpsc;
use tokio::time::Instant;

const IDLE: Duration = Duration::from_secs(90);

pub(super) async fn run(
    relay: Arc<Relay>,
    _guard: FlowGuard,
    mut packets: mpsc::Receiver<Box<[u8]>>,
    src: SocketAddrV4,
    dst: SocketAddrV4,
) {
    let connect = |link, _| async move { connect_udp(&link, dst).await };
    let Some(Dialed { conn, flow, mut cut }) = relay.dial(Proto::Udp, src, dst, connect).await else { return };
    let mut buf = vec![0; 65_536];
    let idle = tokio::time::sleep(IDLE);
    tokio::pin!(idle);
    let mut last = Instant::now();
    loop {
        tokio::select! {
            p = packets.recv() => {
                let Some(p) = p else { return };
                // Losing one datagram is normal for UDP, so errors don't end the conversation.
                if conn.send(&p).await.is_ok() {
                    flow.sent(p.len());
                }
                last = Instant::now();
            }
            r = conn.readable() => {
                if r.is_err() {
                    return;
                }
                for _ in 0..64 {
                    match conn.try_recv(&mut buf) {
                        Ok(n) => {
                            relay.send_udp(dst, src, &buf[..n]);
                            flow.received(n);
                            last = Instant::now();
                        }
                        Err(e) if e.kind() == WouldBlock => break,
                        // Windows' note that an earlier datagram found nobody listening.
                        Err(e) if e.kind() == ConnectionReset => {}
                        Err(_) => return,
                    }
                }
            }
            () = &mut idle => {
                if last.elapsed() >= IDLE {
                    return;
                }
                idle.as_mut().reset(last + IDLE);
            }
            () = cut.wait() => return,
        }
    }
}
