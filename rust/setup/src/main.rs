#![windows_subsystem = "windows"]
//! NetCombine Setup, and Uninstall.exe, which is a copy of it.
use netcombine::installer::{self, Options};
use netcombine::ui;
use std::path::PathBuf;

static PAYLOAD: &[u8] = include_bytes!(concat!(env!("OUT_DIR"), "/payload.gz"));

fn main() {
    let (mut uninstall, mut quiet, mut update, mut dir) = (false, false, false, installer::default_dir());
    let mut args = std::env::args_os().skip(1);
    while let Some(a) = args.next() {
        let a = a.to_string_lossy();
        match a.trim_start_matches('-') {
            "uninstall" => uninstall = true,
            "quiet" => quiet = true,
            "update" => update = true,
            "dir" => dir = args.next().map(PathBuf::from).filter(|d| d.is_absolute()).unwrap_or(dir),
            other => {
                if let Some(d) = other.strip_prefix("dir=").map(PathBuf::from).filter(|d| d.is_absolute()) {
                    dir = d;
                }
            }
        }
    }
    let silent = |_: f64, _: &str| {};
    let result = if update {
        let o = Options { desktop: installer::has_desktop_link(), start_menu: true, update: true };
        let r = installer::install(PAYLOAD, &dir, o, &silent);
        // Either way there is a working NetCombine: after a failure the old files are still there.
        let _ = installer::launch(&dir);
        r
    } else if quiet && uninstall {
        installer::uninstall(&dir, &silent)
    } else if quiet {
        installer::install(PAYLOAD, &dir, Options { desktop: true, start_menu: true, update: false }, &silent)
    } else {
        ui::setup::run(PAYLOAD, dir, uninstall).map_err(|e| e.to_string())
    };
    if let Err(e) = result {
        eprintln!("Setup error: {e}");
        std::process::exit(1);
    }
}
