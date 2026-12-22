//! Gives the virtual adapter its address and points Windows' traffic at it.
//!
//! Two half-internet (`/1`) routes beat every adapter's default route without replacing it, so
//! removing them restores normal internet at once. Only NetCombine's own adapter is changed.
use super::{TUNNEL_IP, TUNNEL_MTU, TUNNEL_NAME, TUNNEL_PREFIX, check, wide};
use std::io::{Error, Result};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::ptr;
use windows_sys::Win32::Foundation::{ERROR_NOT_FOUND, ERROR_OBJECT_ALREADY_EXISTS};
use windows_sys::Win32::NetworkManagement::IpHelper::*;
use windows_sys::Win32::NetworkManagement::Ndis::NET_LUID_LH;
use windows_sys::Win32::Networking::WinSock::{
    ADDRESS_FAMILY, AF_INET, AF_INET6, AF_UNSPEC, IpDadStatePreferred, NlroManual, SOCKADDR_INET,
};

const ROUTES: [IpAddr; 4] = [
    IpAddr::V4(Ipv4Addr::UNSPECIFIED),
    IpAddr::V4(Ipv4Addr::new(128, 0, 0, 0)),
    IpAddr::V6(Ipv6Addr::UNSPECIFIED),
    IpAddr::V6(Ipv6Addr::new(0x8000, 0, 0, 0, 0, 0, 0, 0)),
];

fn sockaddr(ip: IpAddr) -> SOCKADDR_INET {
    let mut sa = SOCKADDR_INET::default();
    match ip {
        IpAddr::V4(v4) => {
            sa.Ipv4.sin_family = AF_INET;
            sa.Ipv4.sin_addr.S_un.S_addr = u32::from_ne_bytes(v4.octets());
        }
        IpAddr::V6(v6) => {
            sa.Ipv6.sin6_family = AF_INET6;
            sa.Ipv6.sin6_addr.u.Byte = v6.octets();
        }
    }
    sa
}

fn luid_of(value: u64) -> NET_LUID_LH {
    NET_LUID_LH { Value: value }
}

/// Interface index of an adapter.
pub fn index_of(luid: u64) -> Result<u32> {
    let mut idx = 0;
    // SAFETY: both pointers are valid for the call.
    check(unsafe { ConvertInterfaceLuidToIndex(&luid_of(luid), &mut idx) })?;
    Ok(idx)
}

/// Gives the adapter its plain name back if Windows called it "NetCombine 2".
pub fn ensure_name(luid: u64) {
    let mut buf = [0u16; 257];
    // SAFETY: the length matches the buffer.
    if unsafe { ConvertInterfaceLuidToAlias(&luid_of(luid), buf.as_mut_ptr(), buf.len()) } != 0 {
        return;
    }
    let len = buf.iter().position(|c| *c == 0).unwrap_or(0);
    let name = String::from_utf16_lossy(&buf[..len]);
    if !name.is_empty() && !name.eq_ignore_ascii_case(TUNNEL_NAME) {
        let (from, to) = (format!("name={name}"), format!("newname={TUNNEL_NAME}"));
        let _ = super::sys::run_hidden("netsh.exe", &["interface", "set", "interface", &from, &to]);
    }
}

/// Address, packet size and DNS servers of the virtual adapter, then the routes.
pub fn configure(luid: u64, dns: &[Ipv4Addr]) -> Result<()> {
    set_address(luid)?;
    for family in [AF_INET, AF_INET6] {
        let done = set_mtu(luid, family);
        if family == AF_INET {
            done?; // IPv6 may be switched off on this PC
        }
    }
    set_dns(luid, dns)?;
    remove(luid);
    for dest in ROUTES {
        if let Err(e) = add_route(luid, dest)
            && dest.is_ipv4()
        {
            remove(luid);
            return Err(e);
        }
    }
    Ok(())
}

fn set_address(luid: u64) -> Result<()> {
    // SAFETY: the row is a plain structure initialised by Windows before use.
    unsafe {
        let mut row = MIB_UNICASTIPADDRESS_ROW::default();
        InitializeUnicastIpAddressEntry(&mut row);
        row.InterfaceLuid = luid_of(luid);
        row.Address = sockaddr(TUNNEL_IP.into());
        row.OnLinkPrefixLength = TUNNEL_PREFIX;
        row.DadState = IpDadStatePreferred; // usable at once, no duplicate check
        match CreateUnicastIpAddressEntry(&row) {
            ERROR_OBJECT_ALREADY_EXISTS => Ok(()),
            code => check(code),
        }
    }
}

fn set_mtu(luid: u64, family: ADDRESS_FAMILY) -> Result<()> {
    // SAFETY: as above.
    unsafe {
        let mut row = MIB_IPINTERFACE_ROW::default();
        InitializeIpInterfaceEntry(&mut row);
        row.InterfaceLuid = luid_of(luid);
        row.Family = family;
        check(GetIpInterfaceEntry(&mut row))?;
        row.NlMtu = TUNNEL_MTU;
        row.UseAutomaticMetric = false;
        row.Metric = 5;
        row.SitePrefixLength = 0; // Windows refuses the row otherwise
        check(SetIpInterfaceEntry(&mut row))
    }
}

fn set_dns(luid: u64, dns: &[Ipv4Addr]) -> Result<()> {
    let list = wide(&dns.iter().map(Ipv4Addr::to_string).collect::<Vec<_>>().join(","));
    // SAFETY: `list` outlives the call, and the flags say which fields are set.
    unsafe {
        let mut guid = Default::default();
        check(ConvertInterfaceLuidToGuid(&luid_of(luid), &mut guid))?;
        let settings = DNS_INTERFACE_SETTINGS {
            Version: DNS_INTERFACE_SETTINGS_VERSION1,
            Flags: u64::from(DNS_SETTING_NAMESERVER),
            NameServer: list.as_ptr().cast_mut(),
            ..Default::default()
        };
        check(SetInterfaceDnsSettings(guid, &settings))
    }
}

fn add_route(luid: u64, dest: IpAddr) -> Result<()> {
    let any = if dest.is_ipv4() { Ipv4Addr::UNSPECIFIED.into() } else { Ipv6Addr::UNSPECIFIED.into() };
    // SAFETY: as above.
    unsafe {
        let mut row = MIB_IPFORWARD_ROW2::default();
        InitializeIpForwardEntry(&mut row);
        row.InterfaceLuid = luid_of(luid);
        row.DestinationPrefix = IP_ADDRESS_PREFIX { Prefix: sockaddr(dest), PrefixLength: 1 };
        row.NextHop = sockaddr(any);
        row.Metric = 0;
        row.Protocol = NlroManual;
        match CreateIpForwardEntry2(&row) {
            ERROR_OBJECT_ALREADY_EXISTS => Ok(()),
            code => check(code),
        }
    }
}

/// Removes NetCombine's routes, restoring normal internet.
pub fn remove(luid: u64) {
    for row in half_routes(luid) {
        // SAFETY: deletes a row Windows itself returned.
        unsafe { DeleteIpForwardEntry2(&row) };
    }
}

/// Whether both routes for normal (IPv4) internet still point at the adapter.
pub fn active(luid: u64) -> bool {
    // SAFETY: Windows filled in the family of every row.
    half_routes(luid).iter().filter(|r| unsafe { r.DestinationPrefix.Prefix.si_family } == AF_INET).count() == 2
}

/// Removes routes left behind by a crash, if the adapter still exists.
pub fn remove_stale() {
    let name = wide(TUNNEL_NAME);
    let mut luid = luid_of(0);
    // SAFETY: the name is NUL-terminated and `luid` is writable.
    unsafe {
        if ConvertInterfaceAliasToLuid(name.as_ptr(), &mut luid) == 0 {
            remove(luid.Value);
        }
    }
}

/// Makes Windows prefer one adapter over routes with metric `others` while NetCombine is off.
/// Windows remembers this.
pub fn put_first(if_index: u32, luid: u64, others: u32) -> Result<()> {
    let route = default_route_metrics().iter().find(|r| r.0 == luid).map_or(0, |r| r.1);
    let metric = others.saturating_sub(route + 1).clamp(1, 10);
    // SAFETY: the row is a plain structure initialised by Windows before use.
    unsafe {
        let mut row = MIB_IPINTERFACE_ROW::default();
        InitializeIpInterfaceEntry(&mut row);
        row.InterfaceLuid = luid_of(luid);
        row.Family = AF_INET;
        check(GetIpInterfaceEntry(&mut row))?;
        row.UseAutomaticMetric = false;
        row.Metric = metric;
        row.SitePrefixLength = 0; // Windows refuses the row otherwise
        check(SetIpInterfaceEntry(&mut row))?;
    }
    // That lasts until Windows restarts; this is what it uses afterwards.
    let (which, metric) = (format!("interface={if_index}"), format!("metric={metric}"));
    let args = ["interface", "ipv4", "set", "interface", &which, &metric, "store=persistent"];
    let out = super::sys::run_hidden("netsh.exe", &args)?;
    if out.status.success() { Ok(()) } else { Err(Error::other(String::from_utf8_lossy(&out.stdout).trim())) }
}

/// Adapter and lowest metric of every IPv4 default route.
pub fn default_route_metrics() -> Vec<(u64, u32)> {
    let mut out: Vec<_> = table(AF_INET, |r| r.DestinationPrefix.PrefixLength == 0)
        .iter()
        // SAFETY: as in `half_routes`.
        .map(|r| (unsafe { r.InterfaceLuid.Value }, r.Metric))
        .collect();
    out.sort_unstable();
    out
}

/// The `/1` routes that belong to one adapter.
fn half_routes(luid: u64) -> Vec<MIB_IPFORWARD_ROW2> {
    // SAFETY: `Value` covers the whole union.
    table(AF_UNSPEC, |r| unsafe { r.InterfaceLuid.Value } == luid && r.DestinationPrefix.PrefixLength == 1)
}

fn table(family: ADDRESS_FAMILY, wanted: impl Fn(&MIB_IPFORWARD_ROW2) -> bool) -> Vec<MIB_IPFORWARD_ROW2> {
    let mut table: *mut MIB_IPFORWARD_TABLE2 = ptr::null_mut();
    // SAFETY: on success the table holds `NumEntries` rows until freed.
    unsafe {
        let code = GetIpForwardTable2(family, &mut table);
        if code != 0 {
            debug_assert_eq!(code, ERROR_NOT_FOUND);
            return Vec::new();
        }
        let rows: &[MIB_IPFORWARD_ROW2] = std::slice::from_raw_parts((&raw const (*table).Table).cast(), (*table).NumEntries as usize);
        let out = rows.iter().filter(|r| wanted(r)).copied().collect();
        FreeMibTable(table.cast());
        out
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn addresses_keep_their_byte_order() {
        // SAFETY: reads back the union field that was just written.
        unsafe {
            let sa = sockaddr("10.254.0.1".parse().unwrap());
            assert_eq!(sa.Ipv4.sin_addr.S_un.S_addr.to_ne_bytes(), [10, 254, 0, 1]);
        }
    }

    #[test]
    fn reading_routes_works_and_unknown_adapters_have_none() {
        assert!(half_routes(u64::MAX).is_empty());
    }
}
