use netcombine::engine::{Engine, Phase};
use std::time::Duration;

/// Console mode, for testing: combine for the given number of seconds, reporting as it goes.
fn main() {
    let secs: u64 = std::env::args().nth(1).and_then(|a| a.parse().ok()).unwrap_or(30);
    let engine = Engine::new().expect("the engine starts");
    if let Err(e) = engine.start() {
        eprintln!("Failed to start NetCombine: {e}");
        std::process::exit(1);
    }
    for _ in 0..secs {
        std::thread::sleep(Duration::from_secs(1));
        let s = engine.status();
        assert!(matches!(s.phase, Phase::Running(_)));
        let links: Vec<_> = s
            .links
            .adapters
            .iter()
            .filter(|l| l.info.usable())
            .map(|l| format!("{} {:.0}/{:.0} ({} conns)", l.info.name, l.rx_mbps, l.tx_mbps, l.active_conns))
            .collect();
        println!("{:.0} Mbps down, {:.0} up | {}", s.links.rx_mbps, s.links.tx_mbps, links.join(", "));
    }
    engine.stop();
    for e in engine.log_entries() {
        println!("{} [{}] {}", e.time, e.level, e.message);
    }
}
