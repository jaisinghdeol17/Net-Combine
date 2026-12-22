//! Finds the PC's internet links.
use super::{TUNNEL_NAME, check};
use crate::model::{AdapterInfo, AdapterKind};
use std::io;
use std::net::Ipv4Addr;
use windows_sys::Win32::Foundation::ERROR_BUFFER_OVERFLOW;
use windows_sys::Win32::NetworkManagement::IpHelper::{
    GAA_FLAG_INCLUDE_GATEWAYS, GetAdaptersAddresses, IP_ADAPTER_ADDRESSES_LH,
};
use windows_sys::Win32::NetworkManagement::Ndis::IfOperStatusUp;
use windows_sys::Win32::Networking::WinSock::{AF_INET, SOCKADDR_IN, SOCKET_ADDRESS};

const IF_ETHERNET: u32 = 6;
const IF_LOOPBACK: u32 = 24;
const IF_WIFI: u32 = 71;
const IF_TUNNEL: u32 = 131;
const IF_WWAN: [u32; 2] = [243, 244];

/// Adapters with an IPv4 address and a gateway, leaving out loopback, VPN and VM adapters.
pub fn list() -> io::Result<Vec<AdapterInfo>> {
    let mut size: u32 = 32 * 1024;
    let mut buf: Vec<u64>;
    let mut tries = 0;
    loop {
        // u64 elements keep the buffer aligned for the structures Windows writes into it.
        buf = vec![0; (size as usize).div_ceil(8)];
        // SAFETY: the buffer is `size` bytes long and aligned.
        let code = unsafe {
            GetAdaptersAddresses(
                AF_INET.into(),
                GAA_FLAG_INCLUDE_GATEWAYS,
                std::ptr::null(),
                buf.as_mut_ptr().cast(),
                &mut size,
            )
        };
        tries += 1;
        if code != ERROR_BUFFER_OVERFLOW || tries == 4 {
            check(code)?;
            break;
        }
    }

    let routes = super::routes::default_route_metrics();
    let mut out: Vec<AdapterInfo> = Vec::new();
    let mut next: *const IP_ADAPTER_ADDRESSES_LH = buf.as_ptr().cast();
    // SAFETY: Windows filled `buf` with a linked list whose pointers all point into it.
    while let Some(a) = unsafe { next.as_ref() } {
        next = a.Next;
        if let Some(mut info) = unsafe { describe(a) } {
            // Windows adds both numbers up.
            info.metric += routes.iter().find(|r| r.0 == info.luid).map_or(0, |r| r.1);
            out.push(info);
        }
    }
    Ok(out)
}

unsafe fn describe(a: &IP_ADAPTER_ADDRESSES_LH) -> Option<AdapterInfo> {
    unsafe {
        if matches!(a.IfType, IF_LOOPBACK | IF_TUNNEL) {
            return None;
        }
        let name = text(a.FriendlyName);
        let description = text(a.Description);
        if name.eq_ignore_ascii_case(TUNNEL_NAME) || is_virtual(&name, &description) {
            return None;
        }

        let mut addr = None;
        let mut u = a.FirstUnicastAddress;
        while let (None, Some(cur)) = (addr, u.as_ref()) {
            addr = ipv4(&cur.Address).map(|ip| (ip, cur.OnLinkPrefixLength));
            u = cur.Next;
        }
        let (ip, prefix_len) = addr.filter(|(ip, _)| !ip.is_link_local())?;

        let mut gateway = None;
        let mut g = a.FirstGatewayAddress;
        while let (None, Some(cur)) = (gateway, g.as_ref()) {
            gateway = ipv4(&cur.Address).filter(|ip| !ip.is_unspecified());
            g = cur.Next;
        }

        let mut dns_servers = Vec::new();
        let mut d = a.FirstDnsServerAddress;
        while let Some(cur) = d.as_ref() {
            dns_servers.extend(ipv4(&cur.Address));
            d = cur.Next;
        }

        let bps = [a.ReceiveLinkSpeed, a.TransmitLinkSpeed].into_iter().filter(|s| *s != u64::MAX).max();
        Some(AdapterInfo {
            if_index: a.Anonymous1.Anonymous.IfIndex,
            luid: a.Luid.Value,
            kind: classify(a.IfType, &name, &description),
            name,
            description,
            ipv4: Some(ip),
            prefix_len,
            gateway: Some(gateway?),
            dns_servers,
            link_mbps: bps.unwrap_or(0) / 1_000_000,
            metric: a.Ipv4Metric,
            up: a.OperStatus == IfOperStatusUp,
        })
    }
}

unsafe fn text(p: *const u16) -> String {
    if p.is_null() {
        return String::new();
    }
    unsafe {
        let len = (0..).take_while(|&i| *p.add(i) != 0).count();
        String::from_utf16_lossy(std::slice::from_raw_parts(p, len))
    }
}

unsafe fn ipv4(sa: &SOCKET_ADDRESS) -> Option<Ipv4Addr> {
    unsafe {
        let p = sa.lpSockaddr;
        if p.is_null() || (sa.iSockaddrLength as usize) < size_of::<SOCKADDR_IN>() || (*p).sa_family != AF_INET {
            return None;
        }
        let v4 = &*p.cast::<SOCKADDR_IN>();
        Some(Ipv4Addr::from(v4.sin_addr.S_un.S_addr.to_ne_bytes()))
    }
}

fn is_virtual(name: &str, desc: &str) -> bool {
    const SKIP: [&str; 17] = [
        "wintun", "wireguard", "tap-windows", "openvpn", "hyper-v", "vethernet", "vmware", "virtualbox", "vbox",
        "tailscale", "zerotier", "radmin", "hamachi", "wsl", "loopback", "teredo", "isatap",
    ];
    let all = format!("{name} {desc}").to_lowercase();
    SKIP.iter().any(|t| all.contains(t))
}

fn classify(if_type: u32, name: &str, desc: &str) -> AdapterKind {
    const PHONE: [&str; 12] = [
        "rndis", "remote ndis", "internet sharing", "mobile", "android", "iphone", "apple mobile", "usb ethernet",
        "wwan", "cellular", "hotspot", "tether",
    ];
    let all = format!("{name} {desc}").to_lowercase();
    let word = |w: &str| all.split(|c: char| !c.is_ascii_alphanumeric()).any(|p| p == w);
    let has = |list: &[&str]| list.iter().any(|t| all.contains(t));
    match if_type {
        IF_WIFI => AdapterKind::WiFi,
        t if IF_WWAN.contains(&t) => AdapterKind::Cellular,
        IF_ETHERNET if has(&PHONE) || word("lte") || word("5g") || word("4g") => AdapterKind::Cellular,
        IF_ETHERNET => AdapterKind::Ethernet,
        _ if has(&["wi-fi", "wifi", "wireless"]) => AdapterKind::WiFi,
        _ if has(&["rndis", "cellular", "mobile"]) => AdapterKind::Cellular,
        _ => AdapterKind::Other,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn recognises_adapter_kinds() {
        assert_eq!(classify(6, "Ethernet", "Realtek PCIe GbE Family Controller"), AdapterKind::Ethernet);
        assert_eq!(classify(6, "Ethernet 2", "Apple Mobile Device Ethernet"), AdapterKind::Cellular);
        assert_eq!(classify(6, "Ethernet 3", "Remote NDIS based Internet Sharing Device"), AdapterKind::Cellular);
        assert_eq!(classify(6, "Ethernet", "Acme 5G Modem"), AdapterKind::Cellular);
        assert_eq!(classify(6, "Ethernet", "Realtek 2.5GbE 15g"), AdapterKind::Ethernet);
        assert_eq!(classify(71, "Wi-Fi", "MediaTek Wi-Fi 6"), AdapterKind::WiFi);
    }

    #[test]
    fn skips_virtual_adapters() {
        assert!(is_virtual("vEthernet (WSL)", "Hyper-V Virtual Ethernet Adapter"));
        assert!(!is_virtual("Ethernet", "Realtek PCIe GbE Family Controller"));
    }

    #[test]
    fn scans_this_pc() {
        for a in list().unwrap() {
            assert!(a.if_index != 0 && a.ipv4.is_some() && a.gateway.is_some() && !a.name.is_empty(), "{a:?}");
        }
    }
}
