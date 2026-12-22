//! The main window, its tray icon, and what connects them to the engine.
use super::dashboard::{self, Action, Memory, Model, Update};
use crate::engine::{Engine, Phase, Status};
use crate::win::tray::{self, Tray};
use crate::win::window::{Instance, Window};
use crate::win::{icon, sys};
use crate::{autostart, ui, updater};
use eframe::egui::{ColorImage, Context, TextureHandle, TextureOptions, Ui, ViewportCommand};
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex, OnceLock};
use std::thread;
use std::time::{Duration, Instant};

/// How often the numbers change. Faster is unreadable.
const REFRESH: Duration = Duration::from_secs(1);
/// The GO animation is shown at least this long, even when starting is quicker.
const CONNECT_ANIMATION: Duration = Duration::from_millis(850);
/// A flipped switch goes back if nothing came of it.
const FLIP_LIMIT: Duration = Duration::from_secs(3);

struct View {
    status: Status,
    peak: (f64, f64),
    error: String,
    pressed: Option<Instant>,
    update: Update,
    release: Option<updater::Release>,
    flipped: HashMap<u32, (bool, Instant)>,
    icons: HashMap<String, Option<TextureHandle>>,
}

struct Shared {
    engine: Arc<Engine>,
    instance: Mutex<Option<Arc<Instance>>>,
    ctx: OnceLock<Context>,
    tray: OnceLock<Tray>,
    view: Mutex<View>,
    window: OnceLock<Window>,
    hidden: AtomicBool,
    quitting: AtomicBool,
    elevating: AtomicBool,
    autostart: AtomicBool,
    told_about_tray: AtomicBool,
    /// Links are switched one after the other, in the order they were clicked.
    switching: Mutex<()>,
}

/// Runs work that may take a while away from the window.
fn background(f: impl FnOnce() + Send + 'static) {
    let _ = thread::Builder::new().name("work".into()).spawn(f);
}

/// Shows the window and returns when the user exits.
pub fn run(engine: Arc<Engine>, instance: Instance, start_in_tray: bool) -> eframe::Result {
    let shared = Arc::new(Shared {
        view: Mutex::new(View {
            status: engine.status(),
            peak: (0.0, 0.0),
            error: String::new(),
            pressed: None,
            update: Update::None,
            release: None,
            flipped: HashMap::new(),
            icons: HashMap::new(),
        }),
        engine,
        instance: Mutex::default(),
        ctx: OnceLock::new(),
        tray: OnceLock::new(),
        window: OnceLock::new(),
        hidden: AtomicBool::new(start_in_tray),
        quitting: AtomicBool::new(false),
        elevating: AtomicBool::new(false),
        autostart: AtomicBool::new(false),
        told_about_tray: AtomicBool::new(start_in_tray),
        switching: Mutex::new(()),
    });
    shared.become_instance(instance);
    let mut options = ui::window("NetCombine — Multi-WAN Internet Combiner", [1080.0, 582.0]);
    options.viewport = options.viewport.with_visible(!start_in_tray);
    let s = shared.clone();
    let result = eframe::run_native(
        "NetCombine",
        options,
        Box::new(move |cc| {
            ui::prepare(&cc.egui_ctx);
            let window = ui::window_handle(cc);
            window.style();
            window.cloak(start_in_tray);
            let _ = s.window.set(window);
            let _ = s.ctx.set(cc.egui_ctx.clone());
            s.clone().start();
            Ok(Box::new(Main { logo: ui::logo(&cc.egui_ctx), shared: s, memory: Memory::default() }))
        }),
    );
    if let Some(t) = shared.tray.get() {
        t.close();
    }
    shared.engine.stop();
    result
}

struct Main {
    shared: Arc<Shared>,
    memory: Memory,
    logo: TextureHandle,
}

impl eframe::App for Main {
    fn logic(&mut self, ctx: &Context, _: &mut eframe::Frame) {
        if ctx.input(|i| i.viewport().close_requested()) && !self.shared.quitting.load(Ordering::Relaxed) {
            ctx.send_viewport_cmd(ViewportCommand::CancelClose);
            self.shared.hide();
        }
    }

    fn ui(&mut self, ui: &mut Ui, _: &mut eframe::Frame) {
        if self.shared.hidden.load(Ordering::Relaxed) {
            if !self.shared.window.get().is_some_and(|w| w.visible()) {
                return; // nobody can see it
            }
            // The library shows every new window by itself, also one that starts in the tray.
            ui.send_viewport_cmd(ViewportCommand::Visible(false));
        }
        let action = {
            let v = self.shared.view.lock().unwrap();
            let flipped = v.flipped.iter().map(|(k, f)| (*k, f.0)).collect();
            let model = Model {
                status: &v.status,
                peak_rx: v.peak.0,
                peak_tx: v.peak.1,
                error: &v.error,
                connecting: v.pressed.is_some_and(|t| t.elapsed() < CONNECT_ANIMATION),
                elevating: self.shared.elevating.load(Ordering::Relaxed),
                update: &v.update,
                flipped: &flipped,
                icons: &v.icons,
                logo: &self.logo,
            };
            dashboard::draw(ui, &model, &mut self.memory)
        };
        match action {
            Some(Action::Minimize) => ui.send_viewport_cmd(ViewportCommand::Minimized(true)),
            Some(a) => self.shared.act(a),
            None => {}
        }
    }
}

impl Shared {
    fn start(self: Arc<Self>) {
        let s = self.clone();
        let _ = self.tray.set(Tray::new(self.tray_info(), move |e| s.tray_event(e)));
        let s = self.clone();
        background(move || {
            s.autostart.store(autostart::enabled(), Ordering::Relaxed);
            s.check_for_update();
        });
        let s = self.clone();
        background(move || {
            while !s.quitting.load(Ordering::Relaxed) {
                thread::sleep(REFRESH);
                s.engine.repair();
            }
        });
        background(move || {
            while !self.quitting.load(Ordering::Relaxed) {
                thread::sleep(REFRESH);
                self.refresh();
            }
        });
    }

    /// Makes this copy the running one, and shows the window whenever another copy is started.
    fn become_instance(self: &Arc<Self>, instance: Instance) {
        let i = Arc::new(instance);
        *self.instance.lock().unwrap() = Some(i.clone());
        let s = self.clone();
        background(move || {
            while i.wait_for_wake() {
                s.show();
            }
        });
    }

    fn give_up_instance(&self) {
        if let Some(i) = self.instance.lock().unwrap().take() {
            i.release();
        }
    }

    fn repaint(&self) {
        if let Some(c) = self.ctx.get().filter(|_| !self.hidden.load(Ordering::Relaxed)) {
            c.request_repaint();
        }
    }

    fn command(&self, c: ViewportCommand) {
        if let Some(ctx) = self.ctx.get() {
            ctx.send_viewport_cmd(c);
            ctx.request_repaint();
        }
    }

    /// Reads the engine and updates everything on screen.
    fn refresh(&self) {
        let status = self.engine.status();
        let running = matches!(status.phase, Phase::Running(_));
        let mut new_icons = Vec::new();
        {
            let mut v = self.view.lock().unwrap();
            if running {
                v.peak = (v.peak.0.max(status.links.rx_mbps), v.peak.1.max(status.links.tx_mbps));
            } else {
                v.peak = (0.0, 0.0);
            }
            let enabled = |id| status.links.adapters.iter().find(|a| a.info.if_index == id).map(|a| a.config.enabled);
            v.flipped.retain(|id, (on, at)| enabled(*id) != Some(*on) && at.elapsed() < FLIP_LIMIT);
            for a in &status.apps {
                if !a.path.is_empty() && !v.icons.contains_key(&a.path) {
                    new_icons.push(a.path.clone());
                }
            }
            v.status = status;
        }
        if let Some(t) = self.tray.get() {
            t.update(self.tray_info());
        }
        self.repaint();
        for path in new_icons {
            let texture = self.ctx.get().and_then(|ctx| {
                let i = icon::of_program(Path::new(&path))?;
                let image = ColorImage::from_rgba_unmultiplied([i.width, i.height], &i.rgba);
                Some(ctx.load_texture(&path, image, TextureOptions::LINEAR))
            });
            self.view.lock().unwrap().icons.insert(path, texture);
            self.repaint();
        }
    }

    fn tray_info(&self) -> tray::Info {
        let v = self.view.lock().unwrap();
        let (s, blocked) = (&v.status, v.update != Update::None);
        let (active, all) = (s.links.active_links, s.links.adapters.len());
        let (tip, toggle, can_toggle) = match s.phase {
            Phase::Running(_) => (format!("Combining Active ({active}/{all} Links)"), "Stop Combining", true),
            Phase::Starting(_) => ("Connecting...".into(), "Connecting...", false),
            Phase::Stopping => ("Stopping...".into(), "Stopping...", false),
            _ if !s.elevated => ("Admin Required".into(), "Start Combining (Admin Required)", false),
            _ if active == 0 => ("Ready (0 Links)".into(), "Start Combining (No Active Links)", false),
            _ => (format!("Ready ({})", super::count(active, "Link", "Links")), "Start Combining", !blocked),
        };
        tray::Info {
            tooltip: format!("NetCombine — {tip}"),
            toggle: toggle.into(),
            can_toggle,
            autostart: self.autostart.load(Ordering::Relaxed),
        }
    }

    fn tray_event(self: &Arc<Self>, e: tray::Event) {
        match e {
            tray::Event::Open => self.show(),
            tray::Event::Toggle => self.toggle(),
            tray::Event::Exit => self.quit(),
            tray::Event::SessionEnd => self.engine.stop(),
            tray::Event::Autostart => {
                let s = self.clone();
                background(move || s.toggle_autostart());
            }
        }
    }

    fn act(self: &Arc<Self>, a: Action) {
        match a {
            Action::Minimize => {}
            Action::Hide => self.hide(),
            Action::Toggle => self.toggle(),
            Action::Elevate => self.elevate(),
            Action::RetryUpdate => {
                let s = self.clone();
                let release = self.view.lock().unwrap().release.clone();
                background(move || match release {
                    Some(r) => s.install_update(r),
                    None => s.check_for_update(),
                });
            }
            Action::SetMode(m) => {
                self.view.lock().unwrap().status.mode = m;
                let s = self.clone();
                background(move || s.engine.set_mode(m));
            }
            Action::SetLink(id, on) => {
                self.view.lock().unwrap().flipped.insert(id, (on, Instant::now()));
                let s = self.clone();
                background(move || {
                    let _turn = s.switching.lock().unwrap();
                    // After several quick clicks only the last one counts.
                    let want = s.view.lock().unwrap().flipped.get(&id).map(|f| f.0);
                    s.engine.set_link_enabled(id, want.unwrap_or(on));
                    s.refresh();
                });
            }
        }
        self.repaint();
    }

    fn hide(&self) {
        self.hidden.store(true, Ordering::Relaxed);
        self.command(ViewportCommand::Visible(false));
        if self.told_about_tray.swap(true, Ordering::Relaxed) {
            return;
        }
        let Some(t) = self.tray.get() else { return };
        let how = "Click the icon to reopen or right-click to Exit.";
        if matches!(self.engine.status().phase, Phase::Running(_)) {
            let body = format!("Multi-WAN combining stays active in the system tray. {how}");
            t.balloon("NetCombine is running in the background", &body);
        } else {
            let body = format!("NetCombine stays ready in the background. {how}");
            t.balloon("NetCombine moved to the system tray", &body);
        }
    }

    fn show(&self) {
        self.hidden.store(false, Ordering::Relaxed);
        if let Some(w) = self.window.get() {
            w.cloak(false);
        }
        self.view.lock().unwrap().status = self.engine.status();
        self.command(ViewportCommand::Visible(true));
        self.command(ViewportCommand::Minimized(false));
        self.command(ViewportCommand::Focus);
    }

    fn quit(self: &Arc<Self>) {
        if self.quitting.swap(true, Ordering::Relaxed) {
            return;
        }
        let s = self.clone();
        background(move || {
            // The window goes at once; restoring the network takes a moment longer.
            s.command(ViewportCommand::Visible(false));
            s.engine.stop();
            s.command(ViewportCommand::Close);
            thread::sleep(Duration::from_secs(3));
            std::process::exit(0); // the window did not close by itself
        });
    }

    fn fail(&self, what: &str, why: &str) {
        self.engine.log().add("error", format!("{what}{why}"));
        self.view.lock().unwrap().error = format!("{what}{why}");
        self.repaint();
    }

    fn toggle(self: &Arc<Self>) {
        let st = self.engine.status();
        let running = matches!(st.phase, Phase::Running(_));
        {
            let mut v = self.view.lock().unwrap();
            let can_start = st.phase == Phase::Stopped && st.elevated && st.links.active_links > 0;
            if !running && (!can_start || v.update != Update::None) {
                return;
            }
            v.error.clear();
            v.pressed = (!running).then(Instant::now);
        }
        let s = self.clone();
        background(move || {
            if running {
                s.engine.stop();
            } else if let Err(e) = s.engine.start() {
                let mut v = s.view.lock().unwrap();
                v.error = e;
                v.pressed = None;
            }
            s.refresh();
        });
        // Shows "Starting" or "Stopping" without waiting for the next refresh.
        let s = self.clone();
        background(move || {
            thread::sleep(Duration::from_millis(60));
            s.refresh();
        });
    }

    fn toggle_autostart(&self) {
        let on = !autostart::enabled();
        let done = if on { std::env::current_exe().and_then(|e| autostart::enable(&e)) } else { autostart::disable() };
        if let Err(e) = done {
            self.fail("Start with Windows: ", &e.to_string());
        }
        self.autostart.store(autostart::enabled(), Ordering::Relaxed);
        if let Some(t) = self.tray.get() {
            t.update(self.tray_info());
        }
    }

    fn elevate(self: &Arc<Self>) {
        if self.elevating.swap(true, Ordering::Relaxed) {
            return;
        }
        let s = self.clone();
        background(move || {
            // Otherwise the new copy would hand over to this one and exit.
            s.give_up_instance();
            match sys::relaunch_elevated() {
                Ok(()) => s.quit(),
                Err(e) => {
                    if let Some(i) = Instance::acquire() {
                        s.become_instance(i);
                    }
                    s.fail("Elevation cancelled or failed: ", &e.to_string());
                }
            }
            s.elevating.store(false, Ordering::Relaxed);
            s.repaint();
        });
    }

    fn set_update(&self, u: Update) {
        self.view.lock().unwrap().update = u;
        self.repaint();
    }

    /// A newer release is always installed before NetCombine can be used. If GitHub can't be
    /// reached, NetCombine opens normally.
    fn check_for_update(self: &Arc<Self>) {
        let Ok(exe) = std::env::current_exe() else { return };
        updater::clean_up(&exe);
        self.set_update(Update::Checking);
        match updater::check(updater::is_installed(&exe)) {
            Ok(Some(r)) => {
                let text = format!("NetCombine {} is available; updating from {}.", r.version, updater::CURRENT);
                self.engine.log().add("info", text);
                self.view.lock().unwrap().release = Some(r.clone());
                self.install_update(r);
            }
            Ok(None) => self.set_update(Update::None),
            Err(e) => {
                self.engine.log().add("warn", format!("Update check failed: {e}"));
                self.set_update(Update::None);
            }
        }
    }

    fn install_update(self: &Arc<Self>, r: updater::Release) {
        let version = r.version.clone();
        match self.try_update(&r) {
            Ok(()) => {
                self.engine.log().add("info", format!("Installing NetCombine {version} and restarting."));
                self.quit();
            }
            Err(why) => {
                self.engine.log().add("error", format!("Update to {version} failed: {why}"));
                self.set_update(Update::Failed { version, why });
                // NetCombine can't be used without the update, so the user has to see this.
                if self.hidden.load(Ordering::Relaxed) {
                    self.show();
                }
            }
        }
    }

    fn try_update(self: &Arc<Self>, r: &updater::Release) -> Result<(), String> {
        let version = r.version.clone();
        self.set_update(Update::Downloading { version: version.clone(), part: 0.0 });
        let mut shown = Instant::now();
        let file: PathBuf = updater::download(r, |part| {
            if shown.elapsed() > Duration::from_millis(50) {
                shown = Instant::now();
                self.set_update(Update::Downloading { version: version.clone(), part });
            }
        })?;
        self.set_update(Update::Installing { version });
        // Normal networking has to be back before the files are replaced.
        self.engine.stop();
        self.give_up_instance();
        let exe = std::env::current_exe().map_err(|e| e.to_string())?;
        updater::apply(&file, &exe, updater::is_installed(&exe)).inspect_err(|_| {
            if let Some(i) = Instance::acquire() {
                self.become_instance(i);
            }
        })
    }
}
