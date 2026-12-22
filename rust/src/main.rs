#![windows_subsystem = "windows"]
use netcombine::config;
use netcombine::engine::{Engine, Phase};
use netcombine::ui;
use netcombine::win::window::Instance;
use std::fs::{self, OpenOptions};
use std::io::Write;
use std::sync::Arc;
use std::time::Duration;

fn main() {
    write_crashes_to_a_file();
    let args: Vec<String> = std::env::args().skip(1).map(|a| a.trim_start_matches('-').to_lowercase()).collect();
    if args.first().is_some_and(|a| a == "headless") {
        return headless(args.get(1).and_then(|a| a.parse().ok()));
    }
    // If NetCombine already runs, this shows its window.
    let Some(instance) = Instance::acquire() else { return };
    let engine = Arc::new(Engine::new().expect("the engine starts"));
    let start_in_tray = args.iter().any(|a| a == "tray");
    if let Err(e) = ui::app::run(engine.clone(), instance, start_in_tray) {
        engine.log().add("error", format!("The window could not be opened: {e}"));
    }
}

/// Combines without a window, for the given number of seconds or until ended. Speeds go to the log.
fn headless(secs: Option<u64>) {
    let engine = Engine::new().expect("the engine starts");
    if let Err(e) = engine.start() {
        engine.log().add("error", format!("Failed to start NetCombine: {e}"));
        std::process::exit(1);
    }
    for _ in 0..secs.unwrap_or(u64::MAX) {
        std::thread::sleep(Duration::from_secs(1));
        engine.repair();
        let s = engine.status();
        if secs.is_none() || !matches!(s.phase, Phase::Running(_)) {
            continue;
        }
        let links: Vec<_> = s
            .links
            .adapters
            .iter()
            .filter(|l| l.info.usable())
            .map(|l| format!("{} {:.0}/{:.0} ({} conns)", l.info.name, l.rx_mbps, l.tx_mbps, l.active_conns))
            .collect();
        let (rx, tx) = (s.links.rx_mbps, s.links.tx_mbps);
        engine.log().add("info", format!("{rx:.0} Mbps down, {tx:.0} up | {}", links.join(", ")));
    }
    engine.stop();
}

/// Without a console a crash would leave no trace, so its details go to crash.log.
fn write_crashes_to_a_file() {
    std::panic::set_hook(Box::new(|info| {
        let path = config::data_dir().join("crash.log");
        if fs::metadata(&path).is_ok_and(|m| m.len() > 1 << 20) {
            let _ = fs::remove_file(&path);
        }
        if let Ok(mut f) = OpenOptions::new().create(true).append(true).open(path) {
            let (version, arch) = (env!("CARGO_PKG_VERSION"), std::env::consts::ARCH);
            let trace = std::backtrace::Backtrace::force_capture();
            let _ = writeln!(f, "=== NetCombine {version} ({arch}) ===\n{info}\n{trace}\n");
        }
    }));
}
