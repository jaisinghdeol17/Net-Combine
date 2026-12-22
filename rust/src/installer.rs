//! Installs and removes NetCombine.
use crate::win::{nla, procs, routes, sys, wintun};
use crate::{autostart, updater};
use std::io::Read;
use std::os::windows::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, Instant};
use std::{env, fs, io, thread};
use windows::Win32::System::Com::{
    CLSCTX_INPROC_SERVER, COINIT_APARTMENTTHREADED, CoCreateInstance, CoInitializeEx, IPersistFile,
};
use windows::Win32::UI::Shell::{IShellLinkDataList, IShellLinkW, SLDF_RUNAS_USER, ShellLink};
use windows::core::{HSTRING, Interface};
use windows_registry::LOCAL_MACHINE;
use windows_sys::Win32::System::Threading::CREATE_NO_WINDOW;

const EXE: &str = "NetCombine.exe";
const UNINSTALL: &str = "Uninstall.exe";
const ABOUT: &str = "NetCombine — Multi-WAN Internet Combiner";
const HOME: &str = "https://github.com/jaisinghdeol17/Net-Combine";
const KEY: &str = r"SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\NetCombine";
/// Uninstall removes exactly these, never a whole folder, so nothing else can get lost.
const FILES: [&str; 6] =
    [EXE, UNINSTALL, "wintun.dll", "NetCombine.exe.tmp", "Uninstall.exe.tmp", "wintun.dll.tmp"];

type Result<T> = std::result::Result<T, String>;
type Progress<'a> = &'a dyn Fn(f64, &str);

#[derive(Clone, Copy, Debug)]
pub struct Options {
    pub desktop: bool,
    pub start_menu: bool,
    /// NetCombine started this Setup and is about to close by itself.
    pub update: bool,
}

fn folder(var: &str, default: &str) -> PathBuf {
    env::var_os(var).filter(|v| !v.is_empty()).map_or_else(|| default.into(), PathBuf::from)
}

pub fn default_dir() -> PathBuf {
    folder("ProgramFiles", r"C:\Program Files").join("NetCombine")
}

fn start_menu() -> PathBuf {
    folder("ProgramData", r"C:\ProgramData").join(r"Microsoft\Windows\Start Menu\Programs\NetCombine")
}

fn desktop_link() -> PathBuf {
    folder("PUBLIC", r"C:\Users\Public").join(r"Desktop\NetCombine.lnk")
}

/// An update keeps the user's choice instead of bringing back a deleted shortcut.
pub fn has_desktop_link() -> bool {
    desktop_link().exists()
}

/// Installs the program packed in `payload` (gzip) to `dir`.
pub fn install(payload: &[u8], dir: &Path, o: Options, progress: Progress) -> Result<()> {
    progress(0.05, "Checking this PC...");
    sys::check_supported_pc()?;
    if payload.is_empty() {
        return Err("this Setup contains no program".into());
    }
    progress(0.10, "Stopping any running NetCombine...");
    stop_running(if o.update { Duration::from_secs(8) } else { Duration::ZERO });
    remove_leftovers();
    copy_files(payload, dir, progress)?;

    let exe = dir.join(EXE);
    let uninstall = dir.join(UNINSTALL);
    if o.start_menu {
        progress(0.80, "Creating Start Menu shortcuts...");
        let menu = start_menu();
        let _ = fs::create_dir_all(&menu);
        let _ = shortcut(&menu.join("NetCombine.lnk"), &exe, "", &exe, ABOUT);
        let _ = shortcut(&menu.join("Uninstall NetCombine.lnk"), &uninstall, "--uninstall", &exe, "Uninstall NetCombine");
    }
    if o.desktop {
        progress(0.88, "Creating Desktop shortcut...");
        let _ = shortcut(&desktop_link(), &exe, "", &exe, ABOUT);
    }
    progress(0.95, "Registering in Windows Apps & Features...");
    register(dir, &exe, &uninstall).map_err(|e| format!("register uninstaller: {e}"))?;
    progress(1.0, "Installation complete.");
    Ok(())
}

fn copy_files(payload: &[u8], dir: &Path, progress: Progress) -> Result<()> {
    progress(0.25, "Preparing installation directory...");
    fs::create_dir_all(dir).map_err(|e| format!("create {}: {e}", dir.display()))?;
    progress(0.45, "Installing NetCombine.exe...");
    let mut exe = Vec::new();
    flate2::read::GzDecoder::new(payload).read_to_end(&mut exe).map_err(|e| format!("unpack NetCombine: {e}"))?;
    write(&dir.join(EXE), &exe)?;
    progress(0.58, "Installing network driver library (wintun.dll)...");
    wintun::install_to(dir).map_err(|e| format!("install wintun.dll: {e}"))?;
    progress(0.68, "Installing uninstaller...");
    let me = env::current_exe().map_err(|e| e.to_string())?;
    let target = dir.join(UNINSTALL);
    if !same_file(&me, &target) {
        write(&target, &fs::read(me).map_err(|e| e.to_string())?)?;
    }
    Ok(())
}

/// Replaces a file in one step, so a failure leaves the old one working.
fn write(path: &Path, data: &[u8]) -> Result<()> {
    let mut tmp = path.as_os_str().to_owned();
    tmp.push(".tmp");
    let fail = |e: io::Error| format!("write {}: {e}", path.display());
    fs::write(&tmp, data).map_err(fail)?;
    // Virus scanners and the closing old version can hold a file for a moment.
    let limit = Instant::now() + Duration::from_secs(5);
    while let Err(e) = fs::rename(&tmp, path) {
        if Instant::now() > limit {
            let _ = fs::remove_file(&tmp);
            return Err(fail(e));
        }
        thread::sleep(Duration::from_millis(200));
    }
    Ok(())
}

fn same_file(a: &Path, b: &Path) -> bool {
    matches!((a.canonicalize(), b.canonicalize()), (Ok(a), Ok(b)) if a == b)
}

/// Gives a running NetCombine `patience` to close by itself, then ends it.
fn stop_running(patience: Duration) {
    let limit = Instant::now() + patience;
    while procs::is_running(EXE) {
        if Instant::now() >= limit {
            let _ = sys::run_hidden("taskkill.exe", &["/IM", EXE, "/F"]);
            thread::sleep(Duration::from_millis(250));
            return;
        }
        thread::sleep(Duration::from_millis(100));
    }
}

fn remove_leftovers() {
    routes::remove_stale();
    nla::remove_profiles(false);
}

/// Starts the installed program.
pub fn launch(dir: &Path) -> io::Result<()> {
    Command::new(dir.join(EXE)).current_dir(dir).spawn().map(drop)
}

pub fn uninstall(dir: &Path, progress: Progress) -> Result<()> {
    progress(0.15, "Stopping NetCombine...");
    stop_running(Duration::ZERO);
    let _ = autostart::disable();
    remove_leftovers();
    progress(0.45, "Removing application files...");
    remove_files(dir);
    progress(0.65, "Removing shortcuts...");
    for name in ["NetCombine.lnk", "Uninstall NetCombine.lnk"] {
        let _ = fs::remove_file(start_menu().join(name));
    }
    let _ = fs::remove_dir(start_menu());
    let _ = fs::remove_file(desktop_link());
    if let Some(home) = env::var_os("USERPROFILE") {
        let _ = fs::remove_file(Path::new(&home).join(r"Desktop\NetCombine.lnk"));
    }
    progress(0.85, "Unregistering from Windows Apps & Features...");
    let _ = LOCAL_MACHINE.remove_tree(KEY);
    progress(1.0, "NetCombine uninstalled.");
    Ok(())
}

fn remove_files(dir: &Path) {
    let me = env::current_exe().unwrap_or_default();
    let mine = dir.join(UNINSTALL);
    let inside = same_file(&me, &mine);
    for f in FILES.iter().map(|f| dir.join(f)).filter(|f| !inside || *f != mine) {
        let _ = fs::remove_file(f);
    }
    if inside {
        // A running program can't delete itself, so a hidden command does it two seconds later.
        let _ = Command::new(sys::system_tool("cmd.exe"))
            .raw_arg(delete_later(&sys::system_tool("ping.exe"), &mine, dir))
            .current_dir(env::temp_dir())
            .creation_flags(CREATE_NO_WINDOW)
            .spawn();
    } else {
        let _ = fs::remove_dir(dir); // only succeeds if it's empty
    }
}

fn delete_later(ping: &Path, file: &Path, dir: &Path) -> String {
    let (ping, file, dir) = (ping.display(), file.display(), dir.display());
    format!(r#"/D /C ""{ping}" -n 3 127.0.0.1 >nul & del /F /Q "{file}" & rmdir "{dir}"""#)
}

fn shortcut(link: &Path, target: &Path, args: &str, icon: &Path, about: &str) -> windows::core::Result<()> {
    let s = |p: &Path| HSTRING::from(p.as_os_str());
    // SAFETY: plain COM calls on objects that live until the end of the function.
    unsafe {
        let _ = CoInitializeEx(None, COINIT_APARTMENTTHREADED);
        let l: IShellLinkW = CoCreateInstance(&ShellLink, None, CLSCTX_INPROC_SERVER)?;
        l.SetPath(&s(target))?;
        l.SetArguments(&HSTRING::from(args))?;
        l.SetWorkingDirectory(&s(target.parent().unwrap_or(target)))?;
        l.SetIconLocation(&s(icon), 0)?;
        l.SetDescription(&HSTRING::from(about))?;
        // "Run as administrator".
        let flags: IShellLinkDataList = l.cast()?;
        flags.SetFlags(flags.GetFlags()? | SLDF_RUNAS_USER.0 as u32)?;
        l.cast::<IPersistFile>()?.Save(&s(link), true)
    }
}

fn register(dir: &Path, exe: &Path, uninstall: &Path) -> windows_registry::Result<()> {
    let k = LOCAL_MACHINE.create(KEY)?;
    let bytes: u64 = FILES.iter().filter_map(|f| fs::metadata(dir.join(f)).ok()).map(|m| m.len()).sum();
    for (name, value) in [
        ("DisplayName", "NetCombine".to_string()),
        ("DisplayVersion", updater::CURRENT.to_string()),
        ("Publisher", "jaisinghdeol17".to_string()),
        ("URLInfoAbout", HOME.to_string()),
        ("HelpLink", format!("{HOME}/issues")),
        ("URLUpdateInfo", format!("{HOME}/releases")),
        ("DisplayIcon", format!("{},0", exe.display())),
        ("InstallLocation", dir.display().to_string()),
        ("UninstallString", format!(r#""{}" --uninstall"#, uninstall.display())),
        ("QuietUninstallString", format!(r#""{}" --uninstall --quiet"#, uninstall.display())),
    ] {
        k.set_string(name, value)?;
    }
    k.set_u32("EstimatedSize", bytes.div_ceil(1024) as u32)?;
    k.set_u32("NoModify", 1)?;
    k.set_u32("NoRepair", 1)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::Write;

    fn temp(name: &str) -> PathBuf {
        let d = env::temp_dir().join(format!("NetCombine {name} {}", std::process::id()));
        fs::create_dir_all(&d).unwrap();
        d
    }

    #[test]
    fn files_are_installed_and_only_those_removed() {
        let dir = temp("install");
        let mut gz = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::fast());
        gz.write_all(b"program").unwrap();
        let payload = gz.finish().unwrap();
        copy_files(&payload, &dir, &|_, _| {}).unwrap();
        copy_files(&payload, &dir, &|_, _| {}).unwrap(); // again, as an update does
        assert_eq!(fs::read(dir.join(EXE)).unwrap(), b"program");
        assert!(dir.join(UNINSTALL).exists() && dir.join("wintun.dll").exists());
        fs::write(dir.join("my notes.txt"), "keep").unwrap();
        remove_files(&dir);
        let left: Vec<_> = fs::read_dir(&dir).unwrap().flatten().map(|e| e.file_name()).collect();
        assert_eq!(left, ["my notes.txt"]);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn shortcuts_run_as_administrator() {
        let dir = temp("link");
        let link = dir.join("x.lnk");
        shortcut(&link, Path::new(r"C:\Windows\notepad.exe"), "--a", Path::new(r"C:\Windows\notepad.exe"), "é").unwrap();
        let b = fs::read(&link).unwrap();
        assert_eq!((b[0], b[0x15] & 0x20), (0x4C, 0x20));
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn a_locked_file_is_waited_for() {
        let dir = temp("lock");
        let f = dir.join("a");
        fs::write(&f, "old").unwrap();
        let held = fs::File::open(&f).unwrap();
        let t = thread::spawn(move || {
            thread::sleep(Duration::from_millis(300));
            drop(held);
        });
        write(&f, b"new").unwrap();
        t.join().unwrap();
        assert_eq!(fs::read(&f).unwrap(), b"new");
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn the_delete_command_really_works() {
        let dir = temp("a & b (c)");
        let file = dir.join(UNINSTALL);
        fs::write(&file, "x").unwrap();
        let line = delete_later(&sys::system_tool("ping.exe"), &file, &dir).replace("-n 3", "-n 1");
        Command::new(sys::system_tool("cmd.exe"))
            .raw_arg(line)
            .current_dir(env::temp_dir())
            .creation_flags(CREATE_NO_WINDOW)
            .status()
            .unwrap();
        assert!(!dir.exists());
    }
}
