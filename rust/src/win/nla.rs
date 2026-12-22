//! Keeps the network's name in Windows plain "NetCombine", without "NetCombine 2, 3, ...".
use super::TUNNEL_NAME;
use std::collections::HashSet;
use windows::Win32::Networking::NetworkListManager::{
    INetwork, INetworkConnection, INetworkListManager, NLM_ENUM_NETWORK_ALL, NetworkListManager,
};
use windows::Win32::System::Com::{CLSCTX_ALL, COINIT_MULTITHREADED, CoCreateInstance, CoInitializeEx};
use windows::core::{BSTR, GUID, Interface};
use windows_registry::LOCAL_MACHINE;

const PROFILES: &str = r"SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Profiles";
const SIGNATURES: [&str; 2] = [
    r"SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Signatures\Unmanaged",
    r"SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkList\Signatures\Managed",
];

fn is_exact(name: &str) -> bool {
    name.trim().eq_ignore_ascii_case(TUNNEL_NAME)
}

/// "NetCombine 2" and the like, or a "NetCombine Legacy" left by older versions.
fn is_duplicate(name: &str) -> bool {
    let name = name.trim().to_ascii_lowercase();
    name.strip_prefix("netcombine ")
        .map(str::trim)
        .is_some_and(|rest| rest == "legacy" || (!rest.is_empty() && rest.bytes().all(|b| b.is_ascii_digit())))
}

/// Removes NetCombine's saved network profiles, so Windows doesn't number the next one.
/// With `duplicates_only`, the current one stays. Other networks are never touched.
pub fn remove_profiles(duplicates_only: bool) {
    let mut removed = HashSet::new();
    remove_keys(PROFILES, |key, id| {
        let name = key.get_string("ProfileName").unwrap_or_default();
        let ours = is_duplicate(&name)
            || !duplicates_only && (is_exact(&name) || is_exact(&key.get_string("Description").unwrap_or_default()));
        if ours {
            removed.insert(id.to_ascii_uppercase());
        }
        ours
    });
    for base in SIGNATURES {
        remove_keys(base, |key, _| {
            removed.contains(&key.get_string("ProfileGuid").unwrap_or_default().trim().to_ascii_uppercase())
                || !duplicates_only && is_exact(&key.get_string("Description").unwrap_or_default())
        });
    }
}

fn remove_keys(base: &str, mut remove: impl FnMut(&windows_registry::Key, &str) -> bool) {
    let Ok(parent) = LOCAL_MACHINE.open(base) else { return };
    let ids: Vec<String> = parent.keys().map(Iterator::collect).unwrap_or_default();
    for id in ids {
        let path = format!(r"{base}\{id}");
        if LOCAL_MACHINE.open(&path).is_ok_and(|k| remove(&k, &id)) {
            let _ = LOCAL_MACHINE.remove_tree(&path);
        }
    }
}

/// Gives the connected virtual adapter's network its plain name.
pub fn name_network(adapter: u128) -> windows::core::Result<()> {
    let adapter = GUID::from_u128(adapter);
    // SAFETY: ordinary COM calls; every interface is released when dropped.
    unsafe {
        let _ = CoInitializeEx(None, COINIT_MULTITHREADED);
        let manager: INetworkListManager = CoCreateInstance(&NetworkListManager, None, CLSCTX_ALL)?;
        let mut current = None;
        let all = manager.GetNetworkConnections()?;
        loop {
            let mut one: [Option<INetworkConnection>; 1] = [None];
            let mut got = 0;
            all.Next(&mut one, Some(&mut got))?;
            let Some(c) = one[0].take().filter(|_| got == 1) else { break };
            if c.GetAdapterId()? == adapter {
                let n = c.GetNetwork()?;
                if n.GetName()? != TUNNEL_NAME {
                    n.SetName(&BSTR::from(TUNNEL_NAME))?;
                }
                current = Some(n.GetNetworkId()?);
            }
        }
        let networks = manager.GetNetworks(NLM_ENUM_NETWORK_ALL)?;
        loop {
            let mut one: [Option<INetwork>; 1] = [None];
            let mut got = 0;
            networks.Next(&mut one, Some(&mut got))?;
            let Some(n) = one[0].take().filter(|_| got == 1) else { break };
            let name = n.GetName()?.to_string();
            if current.is_some() && Some(n.GetNetworkId()?) != current && (is_exact(&name) || is_duplicate(&name)) {
                // Frees the plain name; the leftover is removed at the next start.
                let _ = n.SetName(&BSTR::from("NetCombine Legacy"));
            }
        }
        let _ = manager.as_raw();
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_netcombines_own_names_match() {
        for n in ["NetCombine 2", "netcombine 14", " NetCombine Legacy "] {
            assert!(is_duplicate(n), "{n}");
        }
        for n in ["NetCombine", "NetCombine Home", "NetCombine2", "NetCombine ", "Home 2", ""] {
            assert!(!is_duplicate(n), "{n}");
        }
    }

    #[test]
    fn listing_networks_works_without_changing_any() {
        name_network(1).unwrap(); // no adapter has this identity
    }
}
