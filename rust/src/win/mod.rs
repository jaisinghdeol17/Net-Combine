//! Everything that talks to Windows.
pub mod adapters;
pub mod icon;
pub mod nla;
pub mod procs;
pub mod routes;
pub mod socket;
pub mod sys;
pub mod tray;
pub mod window;
pub mod wintun;

/// Name of the virtual adapter, as shown in Windows Settings.
pub const TUNNEL_NAME: &str = "NetCombine";
pub const TUNNEL_IP: std::net::Ipv4Addr = std::net::Ipv4Addr::new(10, 254, 0, 1);
pub const TUNNEL_PREFIX: u8 = 24;
pub const TUNNEL_MTU: u32 = 1500;

pub(crate) fn wide(s: &str) -> Vec<u16> {
    s.encode_utf16().chain([0]).collect()
}

/// Turns a Win32 status code into a result.
pub(crate) fn check(code: u32) -> std::io::Result<()> {
    if code == 0 { Ok(()) } else { Err(std::io::Error::from_raw_os_error(code as i32)) }
}
