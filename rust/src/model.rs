//! Data shared between the engine and the window.
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use std::net::Ipv4Addr;

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize)]
#[serde(rename_all = "lowercase")]
pub enum Mode {
    #[default]
    Auto,
    Equal,
}

/// Unknown modes in an old or hand-edited config fall back to Auto instead of losing the file.
impl<'de> Deserialize<'de> for Mode {
    fn deserialize<D: serde::Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        Ok(if s == "equal" { Mode::Equal } else { Mode::Auto })
    }
}

impl std::fmt::Display for Mode {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        f.write_str(match self {
            Mode::Auto => "auto",
            Mode::Equal => "equal",
        })
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq)]
pub enum AdapterKind {
    Ethernet,
    WiFi,
    Cellular,
    #[default]
    Other,
}

/// A physical or tethered Windows network adapter.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct AdapterInfo {
    pub if_index: u32,
    pub luid: u64,
    pub name: String,
    pub description: String,
    pub kind: AdapterKind,
    pub ipv4: Option<Ipv4Addr>,
    pub prefix_len: u8,
    pub gateway: Option<Ipv4Addr>,
    pub dns_servers: Vec<Ipv4Addr>,
    pub link_mbps: u64,
    /// Windows' own order when NetCombine is off: the lowest number is used first.
    pub metric: u32,
    pub up: bool,
}

impl AdapterInfo {
    /// Whether the adapter has everything needed to carry traffic.
    pub fn usable(&self) -> bool {
        self.up && self.gateway.is_some() && self.ipv4.is_some()
    }
}

#[derive(Clone, Copy, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct AdapterConfig {
    pub enabled: bool,
}

/// The wired link Windows should use first but does not, if there is one.
pub fn ethernet_to_put_first(links: &[AdapterState]) -> Option<&AdapterInfo> {
    let usable = || links.iter().filter(|l| l.info.usable());
    let wired = |l: &&AdapterState| l.info.kind == AdapterKind::Ethernet;
    // Only one that has internet: putting a dead link first would take the PC offline.
    let best = usable().filter(wired).filter(|l| l.healthy).min_by_key(|l| l.info.metric)?;
    let beaten = usable().filter(|l| !wired(l)).any(|l| l.info.metric <= best.info.metric);
    beaten.then_some(&best.info)
}

#[derive(Clone, Debug, Default)]
pub struct AdapterState {
    pub info: AdapterInfo,
    pub config: AdapterConfig,
    pub healthy: bool,
    /// `None` until a probe succeeds.
    pub latency_ms: Option<u32>,
    pub estimated_mbps: f64,
    pub rx_mbps: f64,
    pub tx_mbps: f64,
    pub rx_bytes: u64,
    pub tx_bytes: u64,
    pub active_conns: i64,
    pub total_conns: u64,
    pub failed_conns: u64,
    /// 0..100, estimated share of new traffic.
    pub effective_share: f64,
    pub last_error: String,
}

/// Settings file. Field names match the Go version, so both read the same config.json.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct AppConfig {
    pub mode: Mode,
    pub dns_servers: Vec<String>,
    /// Keyed by adapter name.
    #[serde(deserialize_with = "null_as_default")]
    pub adapters: BTreeMap<String, AdapterConfig>,
}

fn null_as_default<'de, D, T>(d: D) -> Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + Deserialize<'de>,
{
    Ok(Option::<T>::deserialize(d)?.unwrap_or_default())
}

pub const DEFAULT_DNS: [&str; 2] = ["1.1.1.1", "8.8.8.8"];

impl Default for AppConfig {
    fn default() -> Self {
        Self {
            mode: Mode::Auto,
            dns_servers: DEFAULT_DNS.map(String::from).to_vec(),
            adapters: BTreeMap::new(),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn link(kind: AdapterKind, metric: u32, healthy: bool) -> AdapterState {
        let ip = Some(Ipv4Addr::LOCALHOST);
        let info = AdapterInfo { if_index: metric, kind, metric, up: true, ipv4: ip, gateway: ip, ..Default::default() };
        AdapterState { info, healthy, ..Default::default() }
    }

    #[test]
    fn suggests_ethernet_only_when_another_link_comes_first() {
        use AdapterKind::*;
        let first = |l: &[AdapterState]| ethernet_to_put_first(l).map(|i| i.metric);
        assert_eq!(first(&[link(Ethernet, 25, true), link(WiFi, 50, true)]), None);
        assert_eq!(first(&[link(Ethernet, 55, true), link(WiFi, 50, true)]), Some(55));
        assert_eq!(first(&[link(Ethernet, 55, true), link(Cellular, 25, true)]), Some(55));
        assert_eq!(first(&[link(Ethernet, 25, true), link(WiFi, 25, true)]), Some(25), "a tie is up to chance");
        assert_eq!(first(&[link(Ethernet, 55, false), link(WiFi, 50, true)]), None, "Ethernet has no internet");
        assert_eq!(first(&[link(Ethernet, 55, true), link(Ethernet, 20, true), link(WiFi, 50, true)]), None);
        assert_eq!(first(&[link(Ethernet, 55, true)]), None);
        assert_eq!(first(&[link(WiFi, 50, true)]), None);
    }
}
