//! Outgoing sockets tied to one physical adapter.
use crate::model::AdapterInfo;
use socket2::{Domain, Protocol, SockRef, Socket, TcpKeepalive, Type};
use std::io;
use std::net::{SocketAddr, SocketAddrV4};
use std::os::windows::io::AsRawSocket;
use std::time::Duration;
use tokio::net::{TcpSocket, TcpStream, UdpSocket};
use windows_sys::Win32::Networking::WinSock::{IP_UNICAST_IF, IPPROTO_IP, WSAEADDRNOTAVAIL, setsockopt};

/// Why a connection through a link failed.
#[derive(Debug)]
pub struct DialError {
    pub source: io::Error,
    /// The link's own address no longer exists, so Windows' adapters should be scanned again.
    pub address_gone: bool,
}

impl std::fmt::Display for DialError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        self.source.fmt(f)
    }
}

impl DialError {
    fn setup(source: io::Error) -> Self {
        Self { address_gone: true, source }
    }

    fn connect(source: io::Error) -> Self {
        Self { address_gone: source.raw_os_error() == Some(WSAEADDRNOTAVAIL), source }
    }
}

/// A socket bound to the adapter's address whose packets always leave through that adapter.
fn bound(link: &AdapterInfo, ty: Type, proto: Protocol) -> io::Result<Socket> {
    let ip = link.ipv4.ok_or(io::ErrorKind::AddrNotAvailable)?;
    let s = Socket::new(Domain::IPV4, ty, Some(proto))?;
    // IP_UNICAST_IF takes the interface index in network byte order.
    let idx = link.if_index.to_be();
    // SAFETY: passes a pointer to a live u32 along with its size.
    let rc = unsafe {
        setsockopt(s.as_raw_socket() as usize, IPPROTO_IP, IP_UNICAST_IF, (&raw const idx).cast(), size_of::<u32>() as i32)
    };
    if rc != 0 {
        return Err(io::Error::last_os_error());
    }
    s.set_nonblocking(true)?;
    s.bind(&SocketAddr::from((ip, 0)).into())?;
    Ok(s)
}

/// Opens a TCP connection through one link.
pub async fn connect_tcp(link: &AdapterInfo, to: SocketAddrV4, timeout: Duration) -> Result<TcpStream, DialError> {
    let s = bound(link, Type::STREAM, Protocol::TCP).map_err(DialError::setup)?;
    let s = TcpSocket::from_std_stream(s.into());
    let stream = tokio::time::timeout(timeout, s.connect(to.into()))
        .await
        .map_err(|_| DialError::connect(io::ErrorKind::TimedOut.into()))?
        .map_err(DialError::connect)?;
    // Best effort: the connection works without either option.
    let _ = stream.set_nodelay(true);
    let keep = TcpKeepalive::new().with_time(Duration::from_secs(20)).with_interval(Duration::from_secs(20));
    let _ = SockRef::from(&stream).set_tcp_keepalive(&keep);
    Ok(stream)
}

/// Opens a UDP socket through one link, connected to its destination.
pub async fn connect_udp(link: &AdapterInfo, to: SocketAddrV4) -> Result<UdpSocket, DialError> {
    let s = bound(link, Type::DGRAM, Protocol::UDP).map_err(DialError::setup)?;
    let s = UdpSocket::from_std(s.into()).map_err(DialError::connect)?;
    s.connect(to).await.map_err(DialError::connect)?;
    Ok(s)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::Ipv4Addr;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    fn loopback(ip: [u8; 4]) -> AdapterInfo {
        AdapterInfo { if_index: 1, ipv4: Some(ip.into()), up: true, ..Default::default() }
    }

    fn v4(a: SocketAddr) -> SocketAddrV4 {
        let SocketAddr::V4(a) = a else { panic!("not IPv4") };
        a
    }

    #[tokio::test]
    async fn tcp_leaves_from_the_links_address() {
        let srv = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let link = loopback([127, 0, 0, 5]);
        let mut c = connect_tcp(&link, v4(srv.local_addr().unwrap()), Duration::from_secs(2)).await.unwrap();
        let (mut s, from) = srv.accept().await.unwrap();
        assert_eq!(v4(from).ip(), &Ipv4Addr::new(127, 0, 0, 5));
        c.write_all(b"hi").await.unwrap();
        let mut b = [0; 2];
        s.read_exact(&mut b).await.unwrap();
        assert_eq!(&b, b"hi");
    }

    #[tokio::test]
    async fn udp_round_trip() {
        let srv = UdpSocket::bind("127.0.0.1:0").await.unwrap();
        let c = connect_udp(&loopback([127, 0, 0, 1]), v4(srv.local_addr().unwrap())).await.unwrap();
        c.send(b"ping").await.unwrap();
        let mut b = [0; 8];
        let (n, from) = srv.recv_from(&mut b).await.unwrap();
        srv.send_to(&b[..n], from).await.unwrap();
        assert_eq!(c.recv(&mut b).await.unwrap(), 4);
    }

    #[tokio::test]
    async fn only_a_lost_address_counts_as_gone() {
        let to = SocketAddrV4::new(Ipv4Addr::LOCALHOST, 9);
        let gone = connect_tcp(&loopback([203, 0, 113, 7]), to, Duration::from_secs(1)).await.unwrap_err();
        assert!(gone.address_gone, "{gone}");
        let refused = connect_tcp(&loopback([127, 0, 0, 1]), to, Duration::from_millis(300)).await.unwrap_err();
        assert!(!refused.address_gone, "{refused}");
    }
}
