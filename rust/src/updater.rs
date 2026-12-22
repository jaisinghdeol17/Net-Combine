//! Keeps NetCombine on the latest GitHub release.
//!
//! Every launch asks GitHub for the latest release. A newer one is downloaded, checked against
//! the SHA-256 GitHub publishes for it, installed, and started.
use serde::Deserialize;
use sha2::{Digest, Sha256};
use std::fs::{self, File};
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;
use ureq::tls::{RootCerts, TlsConfig, TlsProvider};

const LATEST: &str = "https://api.github.com/repos/jaisinghdeol17/Net-Combine/releases/latest";
const DOWNLOADS: &str = "https://github.com/jaisinghdeol17/Net-Combine/releases/download/";
pub const CURRENT: &str = env!("CARGO_PKG_VERSION");

type Result<T> = std::result::Result<T, String>;

/// A newer release, with the file this PC needs.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Release {
    pub version: String,
    name: String,
    url: String,
    size: u64,
    sha256: String,
}

#[derive(Deserialize)]
struct Answer {
    tag_name: String,
    #[serde(default)]
    draft: bool,
    #[serde(default)]
    prerelease: bool,
    #[serde(default)]
    assets: Vec<Asset>,
}

#[derive(Deserialize)]
struct Asset {
    name: String,
    browser_download_url: String,
    size: u64,
    digest: Option<String>,
}

fn agent(limit: Duration) -> ureq::Agent {
    // Windows' own TLS and certificates, like every other part of NetCombine.
    let tls = TlsConfig::builder().provider(TlsProvider::NativeTls).root_certs(RootCerts::PlatformVerifier).build();
    ureq::Agent::config_builder()
        .tls_config(tls)
        .https_only(true)
        .user_agent(concat!("NetCombine/", env!("CARGO_PKG_VERSION")))
        .timeout_connect(Some(Duration::from_secs(10)))
        .timeout_global(Some(limit))
        .build()
        .into()
}

/// Setup puts Uninstall.exe next to NetCombine.exe; the portable version has none.
pub fn is_installed(exe: &Path) -> bool {
    exe.with_file_name("Uninstall.exe").exists()
}

fn asset_name(installed: bool) -> String {
    let arch = if cfg!(target_arch = "aarch64") { "-arm64" } else { "" };
    format!("NetCombine{}{arch}.exe", if installed { "-Setup" } else { "" })
}

/// Asks GitHub for the latest release. `None` means this version is up to date.
pub fn check(installed: bool) -> Result<Option<Release>> {
    let mut resp = agent(Duration::from_secs(15))
        .get(LATEST)
        .header("Accept", "application/vnd.github+json")
        .call()
        .map_err(|e| e.to_string())?;
    let text = resp.body_mut().with_config().limit(4 << 20).read_to_string().map_err(|e| e.to_string())?;
    pick(&text, CURRENT, &asset_name(installed))
}

fn pick(answer: &str, current: &str, want: &str) -> Result<Option<Release>> {
    let a: Answer = serde_json::from_str(answer).map_err(|e| format!("read release info: {e}"))?;
    let version = a.tag_name.trim().trim_start_matches('v').to_string();
    if a.draft || a.prerelease || !newer(&version, current) {
        return Ok(None);
    }
    let Some(file) = a.assets.into_iter().find(|f| f.name == want) else {
        return Err(format!("release {version} has no {want}"));
    };
    let sha256 = file.digest.unwrap_or_default().trim_start_matches("sha256:").to_lowercase();
    if sha256.len() != 64 {
        return Err(format!("release {version} has no SHA-256 for {want}"));
    }
    if !file.browser_download_url.starts_with(DOWNLOADS) {
        return Err(format!("unexpected download address for {want}"));
    }
    Ok(Some(Release { version, name: file.name, url: file.browser_download_url, size: file.size, sha256 }))
}

fn parse(v: &str) -> Option<[u32; 3]> {
    let v = v.trim().trim_start_matches('v');
    let v = v.split(['-', '+']).next()?;
    let mut out = [0; 3];
    for (i, part) in v.split('.').enumerate() {
        *out.get_mut(i)? = part.parse().ok()?;
    }
    Some(out)
}

fn newer(a: &str, b: &str) -> bool {
    matches!((parse(a), parse(b)), (Some(a), Some(b)) if a > b)
}

fn download_dir() -> PathBuf {
    std::env::temp_dir().join("NetCombine-update")
}

/// Downloads and verifies the release. `progress` gets the finished part, 0..1.
pub fn download(rel: &Release, progress: impl FnMut(f64)) -> Result<PathBuf> {
    let mut resp = agent(Duration::from_secs(600)).get(&rel.url).call().map_err(|e| e.to_string())?;
    save(rel, &mut resp.body_mut().as_reader(), &download_dir(), progress)
}

fn save(rel: &Release, from: &mut dyn Read, dir: &Path, mut progress: impl FnMut(f64)) -> Result<PathBuf> {
    fs::create_dir_all(dir).map_err(|e| e.to_string())?;
    let done = dir.join(&rel.name);
    let part = dir.join(format!("{}.part", rel.name));
    let result = (|| {
        let mut file = File::create(&part).map_err(|e| e.to_string())?;
        let (mut hash, mut got, mut buf) = (Sha256::new(), 0u64, vec![0; 256 << 10]);
        loop {
            let n = from.read(&mut buf).map_err(|e| e.to_string())?;
            if n == 0 {
                break;
            }
            got += n as u64;
            if got > rel.size {
                return Err("download is larger than expected".into());
            }
            hash.update(&buf[..n]);
            file.write_all(&buf[..n]).map_err(|e| e.to_string())?;
            progress(got as f64 / rel.size as f64);
        }
        if got != rel.size {
            return Err(format!("download incomplete ({got} of {} bytes)", rel.size));
        }
        let hex: String = hash.finalize().iter().map(|b| format!("{b:02x}")).collect();
        if hex != rel.sha256 {
            return Err("downloaded file failed its SHA-256 check".into());
        }
        drop(file);
        fs::rename(&part, &done).map_err(|e| e.to_string())
    })();
    if result.is_err() {
        let _ = fs::remove_file(&part);
    }
    result.map(|()| done)
}

/// Installs a downloaded update and starts it. The caller must exit right after.
///
/// An installed copy runs the new Setup, which replaces the files and starts NetCombine. The
/// portable version renames its own running file and puts the new one in its place.
pub fn apply(file: &Path, exe: &Path, installed: bool) -> Result<()> {
    let dir = exe.parent().unwrap_or(Path::new("."));
    if installed {
        let r = Command::new(file).args(["--quiet", "--update", "--dir"]).arg(dir).current_dir(download_dir()).spawn();
        return r.map(drop).map_err(|e| e.to_string());
    }
    replace(file, exe)?;
    if let Err(e) = Command::new(exe).current_dir(dir).spawn() {
        put_back(exe);
        return Err(e.to_string());
    }
    Ok(())
}

fn old_name(exe: &Path) -> PathBuf {
    let mut name = exe.as_os_str().to_owned();
    name.push(".old");
    name.into()
}

fn replace(file: &Path, exe: &Path) -> Result<()> {
    let _ = fs::remove_file(old_name(exe));
    fs::rename(exe, old_name(exe)).map_err(|e| format!("replace NetCombine: {e}"))?;
    if let Err(e) = fs::copy(file, exe) {
        put_back(exe);
        return Err(format!("replace NetCombine: {e}"));
    }
    Ok(())
}

fn put_back(exe: &Path) {
    let _ = fs::remove_file(exe);
    let _ = fs::rename(old_name(exe), exe);
}

/// Removes what an earlier update left behind.
pub fn clean_up(exe: &Path) {
    let _ = fs::remove_file(old_name(exe));
    let _ = fs::remove_dir_all(download_dir());
}

#[cfg(test)]
mod tests {
    use super::*;

    fn answer(tag: &str, name: &str, url: &str, digest: &str) -> String {
        format!(
            r#"{{"tag_name":"{tag}","assets":[{{"name":"{name}","browser_download_url":"{url}","size":3,"digest":"{digest}"}}]}}"#
        )
    }

    #[test]
    fn versions_compare() {
        assert!(newer("1.0.10", "1.0.9") && newer("v2", "1.9.9") && newer("1.1.0-beta", "1.0.3"));
        assert!(!newer("1.0.3", "1.0.3") && !newer("1.0.2", "1.0.3") && !newer("nonsense", "1.0.3"));
    }

    #[test]
    fn only_safe_releases_are_offered() {
        let sum = "a".repeat(64);
        let (n, u, d) = ("NetCombine.exe", format!("{DOWNLOADS}v2/NetCombine.exe"), format!("sha256:{sum}"));
        assert_eq!(pick(&answer("v2.0.0", n, &u, &d), "1.0.3", n).unwrap().unwrap().sha256, sum);
        assert_eq!(pick(&answer("v1.0.3", n, &u, &d), "1.0.3", n), Ok(None));
        assert!(pick(&answer("v2.0.0", n, "https://example.com/NetCombine.exe", &d), "1.0.3", n).is_err());
        assert!(pick(&answer("v2.0.0", n, &u, ""), "1.0.3", n).is_err());
        assert!(pick(&answer("v2.0.0", "Other.exe", &u, &d), "1.0.3", n).is_err());
        assert!(pick("<html>", "1.0.3", n).is_err());
    }

    #[test]
    fn downloads_are_verified() {
        let dir = std::env::temp_dir().join(format!("NetCombine-test-{}", std::process::id()));
        let sum = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad";
        let mut rel = Release {
            version: "2".into(),
            name: "x.exe".into(),
            url: String::new(),
            size: 3,
            sha256: sum.into(),
        };
        let file = save(&rel, &mut &b"abc"[..], &dir, |_| {}).unwrap();
        assert_eq!(fs::read(&file).unwrap(), b"abc");
        assert!(save(&rel, &mut &b"abcd"[..], &dir, |_| {}).unwrap_err().contains("larger"));
        assert!(save(&rel, &mut &b"ab"[..], &dir, |_| {}).unwrap_err().contains("incomplete"));
        rel.sha256 = "0".repeat(64);
        assert!(save(&rel, &mut &b"abc"[..], &dir, |_| {}).unwrap_err().contains("SHA-256"));

        // Swapping the program file, and undoing it.
        let exe = dir.join("NetCombine.exe");
        fs::write(&exe, "old").unwrap();
        replace(&file, &exe).unwrap();
        assert_eq!((fs::read(&exe).unwrap(), fs::read(old_name(&exe)).unwrap()), (b"abc".to_vec(), b"old".to_vec()));
        put_back(&exe);
        assert_eq!(fs::read(&exe).unwrap(), b"old");
        fs::remove_dir_all(dir).unwrap();
    }

    /// Needs internet: talks to the real GitHub.
    #[test]
    #[ignore]
    fn github_answers() {
        let text = agent(Duration::from_secs(15)).get(LATEST).call().unwrap().body_mut().read_to_string().unwrap();
        for installed in [true, false] {
            let rel = pick(&text, "0.0.1", &asset_name(installed)).unwrap().unwrap();
            println!("{} {} {} bytes", rel.version, rel.name, rel.size);
        }
    }
}
