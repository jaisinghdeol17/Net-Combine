//! Settings in `%LOCALAPPDATA%\NetCombine\config.json`.
use crate::model::{AppConfig, DEFAULT_DNS};
use std::path::{Path, PathBuf};
use std::{env, fs, io};

/// Folder holding NetCombine's settings and logs.
pub fn data_dir() -> PathBuf {
    env::var_os("LOCALAPPDATA")
        .filter(|v| !v.is_empty())
        .map_or_else(env::temp_dir, PathBuf::from)
        .join("NetCombine")
}

fn default_path() -> PathBuf {
    data_dir().join("config.json")
}

/// Reads the settings, returning defaults when the file is missing or unreadable.
pub fn load() -> AppConfig {
    load_from(&default_path())
}

pub fn save(cfg: &AppConfig) -> io::Result<()> {
    save_to(&default_path(), cfg)
}

fn load_from(path: &Path) -> AppConfig {
    let mut cfg: AppConfig = fs::read(path)
        .ok()
        .and_then(|data| serde_json::from_slice(&data).ok())
        .unwrap_or_default();
    if cfg.dns_servers.is_empty() {
        cfg.dns_servers = DEFAULT_DNS.map(String::from).to_vec();
    }
    cfg
}

/// Writes to a temporary file first, so a crash or power loss can't leave half a file behind.
fn save_to(path: &Path, cfg: &AppConfig) -> io::Result<()> {
    if let Some(dir) = path.parent() {
        fs::create_dir_all(dir)?;
    }
    let tmp = path.with_extension("json.tmp");
    fs::write(&tmp, serde_json::to_vec_pretty(cfg)?)?;
    fs::rename(&tmp, path)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::model::{AdapterConfig, Mode};

    fn temp_file(name: &str) -> PathBuf {
        env::temp_dir().join(format!("netcombine-test-{}-{name}", std::process::id())).join("config.json")
    }

    #[test]
    fn reads_the_go_versions_file() {
        let p = temp_file("go");
        fs::create_dir_all(p.parent().unwrap()).unwrap();
        fs::write(&p, r#"{"mode":"equal","dnsServers":["1.1.1.1","8.8.8.8"],"adapters":{"Wi-Fi":{"enabled":false}}}"#).unwrap();
        let cfg = load_from(&p);
        assert_eq!(cfg.mode, Mode::Equal);
        assert_eq!(cfg.adapters["Wi-Fi"], AdapterConfig { enabled: false });
        fs::remove_dir_all(p.parent().unwrap()).unwrap();
    }

    #[test]
    fn missing_broken_and_odd_files_are_survivable() {
        assert_eq!(load_from(Path::new("Z:\\nope\\config.json")), AppConfig::default());
        let p = temp_file("odd");
        fs::create_dir_all(p.parent().unwrap()).unwrap();
        fs::write(&p, "{ not json").unwrap();
        assert_eq!(load_from(&p), AppConfig::default());
        fs::write(&p, r#"{"mode":"adaptive","dnsServers":[],"adapters":null}"#).unwrap();
        assert_eq!(load_from(&p), AppConfig::default());
        fs::remove_dir_all(p.parent().unwrap()).unwrap();
    }

    #[test]
    fn save_then_load_round_trips() {
        let p = temp_file("rt");
        let mut cfg = AppConfig { mode: Mode::Equal, ..Default::default() };
        cfg.adapters.insert("Ethernet 2".into(), AdapterConfig { enabled: true });
        save_to(&p, &cfg).unwrap();
        save_to(&p, &cfg).unwrap(); // overwriting must work too
        assert_eq!(load_from(&p), cfg);
        fs::remove_dir_all(p.parent().unwrap()).unwrap();
    }
}
