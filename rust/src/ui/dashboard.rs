//! The two screens of the main window: the GO screen and the dashboard.
use super::*;
use crate::apps::AppUsage;
use crate::engine::{Phase, Status};
use crate::model::{AdapterKind, AdapterState, Mode};
use std::f32::consts::PI;
use std::time::Duration;

/// What the user asked for.
#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Action {
    Minimize,
    Hide,
    Toggle,
    Elevate,
    RetryUpdate,
    SetMode(Mode),
    SetLink(u32, bool),
}

/// The required update at launch.
#[derive(Clone, Debug, Default, PartialEq)]
pub enum Update {
    #[default]
    None,
    Checking,
    Downloading { version: String, part: f64 },
    Installing { version: String },
    Failed { version: String, why: String },
}

/// Everything that is shown.
pub struct Model<'a> {
    pub status: &'a Status,
    pub peak_rx: f64,
    pub peak_tx: f64,
    pub error: &'a str,
    /// GO was pressed a moment ago.
    pub connecting: bool,
    /// Windows is asking for administrator permission.
    pub elevating: bool,
    pub update: &'a Update,
    /// Switches flipped but not yet applied.
    pub flipped: &'a HashMap<u32, bool>,
    pub icons: &'a HashMap<String, Option<TextureHandle>>,
    pub logo: &'a TextureHandle,
}

/// What the window remembers between frames.
#[derive(Default)]
pub struct Memory {
    pub motion: Motion,
    dashboard: bool,
    order: Vec<String>,
}

pub fn mbps(v: f64) -> String {
    match v {
        v if v < 0.05 => "0 Mbps".into(),
        v if v >= 9.95 => format!("{v:.0} Mbps"),
        v => format!("{v:.1} Mbps"),
    }
}

fn bytes(n: u64) -> String {
    if n < 1024 {
        return format!("{n} B");
    }
    let (mut v, mut unit) = (n as f64 / 1024.0, 0);
    while v >= 1024.0 && unit < 3 {
        v /= 1024.0;
        unit += 1;
    }
    let digits = usize::from(v < 100.0);
    format!("{v:.digits$} {}", ["KB", "MB", "GB", "TB"][unit])
}

fn duration(d: Duration) -> String {
    let s = d.as_secs();
    match (s / 3600, s % 3600 / 60, s % 60) {
        (0, 0, s) => format!("{s}s"),
        (0, m, s) => format!("{m}m {s:02}s"),
        (h, m, _) => format!("{h}h {m:02}m"),
    }
}

/// Draws the whole window and returns what was clicked.
pub fn draw(ui: &mut Ui, m: &Model, memory: &mut Memory) -> Option<Action> {
    memory.motion.begin(ui.ctx());
    let s = m.status;
    let on = matches!(s.phase, Phase::Running(_) | Phase::Stopping) && !m.connecting;
    if on != memory.dashboard {
        memory.dashboard = on;
        memory.motion.set("screen", 0.0);
    }
    let fade = memory.motion.to("screen", 1.0, 0.11);
    let mut cv = Canvas::new(ui, &mut memory.motion);
    cv.p.rect_filled(cv.ui.max_rect(), 0, c(BG));
    let mut action = top_bar(&mut cv, m);
    let blocked = *m.update != Update::None;
    let animated = if blocked {
        action = action.or(update_screen(&mut cv, m));
        false
    } else {
        // A new screen fades in while rising a little.
        cv.p.multiply_opacity(fade as f32);
        let rise = (10.0 * (1.0 - fade)) as f32;
        if on {
            action = action.or(dashboard(&mut cv, m, &mut memory.order, rise));
            false
        } else {
            action = action.or(go_screen(&mut cv, m, rise));
            // The ripples rest while another window is in use.
            let watched = cv.ui.input(|i| i.focused);
            s.elevated && (m.connecting || watched && s.links.active_links > 0)
        }
    };
    if memory.motion.moving {
        // 60 a second is smooth; a fast screen would otherwise double or triple the work.
        ui.request_repaint_after(Duration::from_millis(16));
    } else if animated {
        ui.request_repaint_after(Duration::from_millis(33));
    }
    action
}

fn starting(m: &Model) -> bool {
    m.connecting || matches!(m.status.phase, Phase::Starting(_))
}

fn top_bar(cv: &mut Canvas, m: &Model) -> Option<Action> {
    let s = m.status;
    let pressed = cv.title_bar(m.logo, 20.0);
    let w = cv.text(43.0, 19.0, At::Left, "NetCombine", Font(13.0, Weight::Bold, TEXT));
    let x = 43.0 + w + 6.0;
    let version = concat!("v", env!("CARGO_PKG_VERSION"));
    let w = cv.text(x, 19.5, At::Left, version, Font(11.0, Weight::Regular, MUTED));
    let (active, all) = (s.links.active_links, s.links.adapters.len());
    let (label, fg, tint) = if !s.elevated {
        ("Admin Required".into(), AMBER, mix(INNER, AMBER, 0.1))
    } else if starting(m) {
        ("Connecting".into(), CYAN, mix(INNER, CYAN, 0.11))
    } else if matches!(s.phase, Phase::Running(_)) {
        (format!("{active}/{all} Links Active"), GREEN, mix(INNER, GREEN, 0.1))
    } else {
        (format!("Ready • {}", count(active, "Link", "Links")), MUTED, SURFACE)
    };
    let x = x + w + 10.0;
    let r = Rect::from_min_size(pos2(x, 9.0), vec2(cv.width(&label, 10.5, Weight::SemiBold) + 30.0, 20.0));
    cv.card(r, 10, tint, Some(over(WHITE, LINE, tint)));
    cv.dot(x + 11.0, 19.0, 6.0, if fg == MUTED { GREY } else { fg });
    cv.text(x + 20.0, 19.0, At::Left, &label, Font(10.5, Weight::SemiBold, fg));
    pressed.map(|b| if b == TitleButton::Close { Action::Hide } else { Action::Minimize })
}

/// Shows an error if there is one, and returns its height.
fn error_banner(cv: &Canvas, m: &Model, top: f32) -> f32 {
    let msg = if m.status.last_error.is_empty() { m.error } else { &m.status.last_error };
    if msg.is_empty() {
        return 0.0;
    }
    const RED_HOT: Rgb = [239, 68, 68];
    let g = cv.galley(&sentence(msg), Font(12.0, Weight::Medium, [252, 165, 165]), 980.0, 2);
    let size = g.size() + vec2(42.0, 18.0);
    let r = Rect::from_min_size(pos2(540.0 - size.x / 2.0, top), size);
    cv.card(r, 10, mix(INNER, RED_HOT, 0.1), Some(over(RED_HOT, 0.35, BG)));
    cv.dot(r.left() + 15.5, r.center().y, 7.0, RED_TEXT);
    cv.p.galley(r.min + vec2(28.0, 9.0), g, Color32::WHITE);
    size.y
}

const SWITCH: Vec2 = vec2(130.0, 33.0);

/// The Equal | Auto switch, with its top left corner at `at`.
fn mode_switch(cv: &mut Canvas, at: Pos2, mode: Mode) -> Option<Action> {
    let equal = cv.motion.to("mode", f64::from(u8::from(mode == Mode::Equal)), 0.08);
    cv.card(Rect::from_min_size(at, SWITCH), 10, BG, Some(over(WHITE, LINE, BG)));
    let mut action = None;
    let equal_w = cv.width("Equal", 12.0, Weight::Bold) + 28.0;
    let auto_x = 3.0 + equal_w + 2.0;
    for (x, w, label, to, chosen) in [
        (3.0, equal_w, "Equal", Mode::Equal, equal),
        (auto_x, SWITCH.x - 3.0 - auto_x, "Auto", Mode::Auto, 1.0 - equal),
    ] {
        let r = Rect::from_min_size(at + vec2(x, 3.0), vec2(w, SWITCH.y - 6.0));
        let resp = cv.click(r, label);
        let hover = cv.hover(&resp);
        cv.p.rect_filled(r, 8, c(mix(mix(BG, [32, 32, 38], hover), PRIMARY, chosen)));
        let fg = mix(MUTED, WHITE, chosen.max(hover * 0.35));
        cv.text(r.center().x, r.center().y, At::Middle, label, Font(12.0, Weight::Bold, fg));
        if resp.clicked() && mode != to {
            action = Some(Action::SetMode(to));
        }
    }
    action
}

fn go_screen(cv: &mut Canvas, m: &Model, rise: f32) -> Option<Action> {
    let s = m.status;
    let busy = starting(m);
    let mut action = None;
    let top = 57.0 + error_banner(cv, m, 57.0 + rise);
    let chips: Vec<_> = s.links.adapters.iter().filter(|a| a.config.enabled).take(4).collect();
    let mut height = 392.0;
    if !s.elevated {
        height += 12.0 + Canvas::BUTTON_H;
    }
    if !chips.is_empty() {
        height += 35.0;
    }
    let mut y = top + ((564.0 - top - height) / 2.0).max(-20.0) + rise;

    let usable = s.elevated && (s.links.active_links > 0 || busy);
    if orb(cv, pos2(540.0, y + 145.0), usable, busy) && usable && !busy {
        action = Some(Action::Toggle);
    }
    y += 304.0;

    let (label, colour) = if !s.elevated {
        ("Administrator access is needed to create the virtual adapter".into(), AMBER)
    } else if let Phase::Starting(step) = s.phase {
        (step.to_string(), CYAN)
    } else if busy {
        ("Connecting active links...".into(), CYAN)
    } else if s.phase == Phase::Stopping {
        ("Restoring normal internet...".into(), MUTED)
    } else if s.links.active_links == 0 {
        ("Connect an internet adapter to begin".into(), RED_TEXT)
    } else {
        (count(s.links.active_links, "Active Connection Ready", "Active Connections Ready"), MUTED)
    };
    cv.text(540.0, y + 8.5, At::Middle, &label, Font(14.0, Weight::SemiBold, colour));
    y += 17.0;
    if !s.elevated {
        y += 12.0;
        let label = if m.elevating { "Waiting for permission..." } else { "Restart as Administrator" };
        let right = 540.0 + cv.button_width(label) / 2.0;
        if cv.button(right, y, label, AMBER_BUTTON, !m.elevating) {
            action = Some(Action::Elevate);
        }
        y += Canvas::BUTTON_H;
    }
    if !chips.is_empty() {
        y += 12.0;
        link_chips(cv, &chips, y);
        y += 23.0;
    }
    y += 16.0;
    action = action.or(mode_switch(cv, pos2(540.0 - SWITCH.x / 2.0, y), s.mode));
    y += SWITCH.y + 15.0;
    let hint = match s.mode {
        Mode::Auto => "Auto scales traffic share by link speed",
        Mode::Equal => "Equal divides traffic share evenly across links",
    };
    cv.text(540.0, y, At::Middle, hint, Font(11.5, Weight::Regular, MUTED));
    action
}

fn link_chips(cv: &Canvas, links: &[&AdapterState], top: f32) {
    let chips: Vec<_> = links
        .iter()
        .map(|a| {
            let detail = match a.latency_ms {
                _ if !a.healthy => "offline".into(),
                Some(ms) => format!("{ms} ms"),
                None => String::new(),
            };
            let name = cv.galley(&a.info.name, Font(11.5, Weight::SemiBold, TEXT), 180.0, 1);
            let detail = cv.galley(&detail, Font(11.0, Weight::Regular, MUTED), 80.0, 1);
            let gap = if detail.is_empty() { 0.0 } else { 6.0 };
            let w = 32.0 + name.size().x + gap + detail.size().x;
            (a, name, gap, detail, w)
        })
        .collect();
    let total = chips.iter().map(|x| x.4).sum::<f32>() + 8.0 * (chips.len() - 1) as f32;
    let mut x = 540.0 - total / 2.0;
    for (a, name, gap, detail, w) in chips {
        let r = Rect::from_min_size(pos2(x, top), vec2(w, 23.0));
        cv.card(r, 8, INNER, Some(over(WHITE, LINE, BG)));
        cv.dot(x + 12.5, r.center().y, 7.0, if a.healthy { kind_colour(a.info.kind) } else { AMBER });
        let mid = r.center().y;
        let name_w = name.size().x;
        cv.p.galley(pos2(x + 22.0, mid - name.size().y / 2.0), name, Color32::WHITE);
        cv.p.galley(pos2(x + 22.0 + name_w + gap, mid - detail.size().y / 2.0), detail, Color32::WHITE);
        x += w + 8.0;
    }
}

/// The big round GO button. Returns whether it was clicked.
fn orb(cv: &mut Canvas, mid: Pos2, usable: bool, busy: bool) -> bool {
    const INNER_R: f32 = 96.0;
    const OUTER_R: f32 = 108.0;
    let resp = cv.click(Rect::from_center_size(mid, Vec2::splat(2.0 * OUTER_R)), "go");
    // The corners of the square around the circle don't count.
    let inside = |p: Option<Pos2>| p.is_none_or(|p| p.distance(mid) <= OUTER_R);
    let hovered = usable && resp.hovered() && inside(resp.hover_pos());
    let hover = cv.motion.to("go hover", f64::from(u8::from(hovered)), 0.07);
    let start = cv.motion.to("go start", f64::from(u8::from(busy)), 0.16);
    let t = cv.ui.input(|i| i.time);

    let disc = |r: f32, colour: Rgb| cv.p.circle_filled(mid, r, c(colour));
    let boost = (1.0 + 0.45 * hover + 0.85 * start).min(1.85);
    let halo1 = over(CYAN, 10.0 / 255.0 * boost, BG);
    let halo2 = over(CYAN, 16.0 / 255.0 * boost, halo1);
    let core = mix(mix([14, 14, 18], [18, 21, 28], hover), [18, 24, 32], start);
    let core = over(CYAN, (20.0 + 12.0 * hover.max(start)) / 255.0, core);
    if usable {
        disc(INNER_R + 26.0, halo1);
        disc(INNER_R + 12.0, halo2);
        disc(INNER_R, core);
    } else {
        disc(INNER_R, [14, 14, 18]);
    }

    let idle = 1.0 - start;
    if idle > 0.001 && usable {
        // Slow ripples running outwards.
        for phase in [0.0, 0.5] {
            let p = (t * 0.42 + phase).fract();
            let r = OUTER_R + 24.0 * (1.0 - (1.0 - p).powi(3)) as f32;
            let under = if r > INNER_R + 26.0 { BG } else { halo1 };
            cv.ring(mid, r, 1.2, over(CYAN, 80.0 / 255.0 * (1.0 - p).powi(2) * idle, under));
        }
        let pulse = 0.5 + 0.5 * (t * 2.4).sin() as f32;
        cv.ring(mid, OUTER_R + 2.0 * pulse, 1.3, over(CYAN, 0.45 * idle, halo2));
        cv.ring(mid, INNER_R, 2.1, over(CYAN, idle, halo2));
        cv.ring(mid, INNER_R - 5.0, 0.8, over(WHITE, 0.11 * idle, core));
    } else if !usable {
        cv.ring(mid, OUTER_R, 1.3, over(GREY, 0.22, BG));
        cv.ring(mid, INNER_R, 2.1, over(GREY, 0.55, BG));
    }
    if start > 0.001 {
        // Two comets circling in opposite directions.
        let pulse = 0.5 + 0.5 * (t * 5.2).sin() as f32;
        cv.ring(mid, OUTER_R + 2.0 * pulse, 1.2, over(CYAN, 0.22 * start, halo2));
        cv.ring(mid, INNER_R, 1.6, over([125, 211, 252], 0.29 * start, halo2));
        let turn = (t * 4.6).rem_euclid(200.0 * std::f64::consts::PI) as f32;
        comet(cv, mid, INNER_R, 3.4, turn, 0.95 * PI, CYAN, start, halo2);
        comet(cv, mid, OUTER_R, 2.0, PI - turn * 0.72, 0.65 * PI, GREEN, 0.86 * start, halo1);
    }
    let go = if usable { [244, 248, 255] } else { over(GREY, 0.55, INNER) };
    cv.text(mid.x, mid.y, At::Middle, "GO", Font(42.0, Weight::ExtraBold, go));
    usable && resp.clicked() && inside(resp.interact_pointer_pos())
}

#[allow(clippy::too_many_arguments)]
fn comet(cv: &Canvas, mid: Pos2, r: f32, width: f32, head: f32, tail: f32, colour: Rgb, strength: f64, under: Rgb) {
    const PARTS: usize = 24;
    let at = |a: f32| mid + r * Vec2::angled(a);
    for i in 0..PARTS {
        let near = (i + 1) as f32 / PARTS as f32;
        let from = head - tail + tail * i as f32 / PARTS as f32;
        let step = tail / PARTS as f32 * 1.1 / 4.0;
        let points = (0..=4).map(|k| at(from + step * k as f32)).collect();
        let stroke = Stroke::new(width * (0.28 + 0.72 * near), c(over(colour, strength * f64::from(near * near), under)));
        cv.p.add(Shape::line(points, stroke));
    }
    cv.p.circle_filled(at(head), width * 1.6, c(over(colour, 0.35 * strength, under)));
    cv.p.circle_filled(at(head), (width * 0.85).max(2.0), c(over([240, 250, 255], strength, under)));
}

fn dashboard(cv: &mut Canvas, m: &Model, order: &mut Vec<String>, rise: f32) -> Option<Action> {
    let mut y = 51.0 + rise;
    let banner = error_banner(cv, m, y);
    if banner > 0.0 {
        y += banner + 8.0;
    }
    let mut action = control_card(cv, m, y);
    totals_card(cv, m, y);
    y += 131.0;
    action = action.or(links(cv, m, y));
    y += 178.0;
    top_apps(cv, m, order, Rect::from_min_max(pos2(14.0, y), pos2(1066.0, 570.0 + rise)));
    action
}

fn control_card(cv: &mut Canvas, m: &Model, y: f32) -> Option<Action> {
    let s = m.status;
    let running = matches!(s.phase, Phase::Running(_));
    let line = over(WHITE, LINE, SURFACE);
    cv.card(Rect::from_min_max(pos2(14.0, y), pos2(492.5, y + 122.0)), 13, SURFACE, Some(over(GREEN, 0.36, BG)));
    let (dot, title, button) = if running {
        (GREEN, "Combining Active", "Stop Combining")
    } else {
        (AMBER, "Stopping...", "Stopping...")
    };
    let meta = if running {
        format!("{} of {} links combined", s.links.active_links, s.links.adapters.len())
    } else {
        "Restoring normal internet".into()
    };
    cv.dot(33.5, y + 29.5, 9.0, dot);
    cv.text(48.5, y + 23.0, At::Left, title, Font(15.5, Weight::Bold, TEXT));
    cv.text(48.5, y + 39.5, At::Left, &meta, Font(11.5, Weight::Regular, MUTED));
    let mut action = cv.button(477.5, y + 14.0, button, RED, running).then_some(Action::Toggle);
    cv.hline(29.0, 477.5, y + 61.5, line);
    cv.text(29.0, y + 83.0, At::Left, "LOAD BALANCING", Font(10.0, Weight::Bold, MUTED));
    let about = match s.mode {
        Mode::Auto => "Shares traffic by link speed & latency",
        Mode::Equal => "Splits traffic evenly across links",
    };
    cv.text(29.0, y + 100.5, At::Left, about, Font(12.0, Weight::Regular, TEXT));
    action = action.or(mode_switch(cv, pos2(477.5 - SWITCH.x, y + 76.0), s.mode));
    action
}

fn totals_card(cv: &Canvas, m: &Model, y: f32) {
    let l = &m.status.links;
    cv.card(Rect::from_min_max(pos2(504.5, y), pos2(1066.0, y + 122.0)), 13, SURFACE, Some(over(WHITE, LINE, SURFACE)));
    let peak = |v| format!("Peak {}", mbps(v));
    let flows = count(l.active_conns.max(0) as usize, "Flow", "Flows");
    for (x, title, value, colour) in [
        (522.5, "DOWNLOAD", mbps(l.rx_mbps), CYAN),
        (711.0, "UPLOAD", mbps(l.tx_mbps), VIOLET),
        (900.5, "SESSION", flows, TEXT),
    ] {
        cv.text(x, y + 33.0, At::Left, title, Font(10.0, Weight::Bold, MUTED));
        cv.text_in(x, y + 58.0, At::Left, &value, Font(21.0, Weight::ExtraBold, colour), 168.0);
    }
    cv.text(522.5, y + 86.0, At::Left, &peak(m.peak_rx), Font(11.5, Weight::Medium, MUTED));
    cv.text(711.0, y + 86.0, At::Left, &peak(m.peak_tx), Font(11.5, Weight::Medium, MUTED));
    let (up, colour) = match m.status.phase {
        Phase::Running(since) => (format!("Up {}", duration(since.elapsed())), GREEN),
        _ => ("Idle".into(), MUTED),
    };
    cv.dot(904.0, y + 86.0, 7.0, colour);
    cv.text(914.0, y + 86.0, At::Left, &up, Font(11.5, Weight::SemiBold, colour));
    for x in [697.0, 886.0] {
        cv.vline(x, y + 24.5, y + 96.5, over(WHITE, LINE, SURFACE));
    }
}

fn links(cv: &mut Canvas, m: &Model, y: f32) -> Option<Action> {
    let all = &m.status.links.adapters;
    let w = cv.text(14.0, y + 11.0, At::Left, "Network Connections", Font(14.5, Weight::Bold, TEXT));
    let n = all.len().to_string();
    let pill = Rect::from_min_size(pos2(14.0 + w + 8.0, y), vec2(cv.width(&n, 11.0, Weight::SemiBold) + 20.0, 22.0));
    cv.card(pill, 11, SURFACE2, Some(over(WHITE, LINE, SURFACE2)));
    cv.text(pill.center().x, pill.center().y, At::Middle, &n, Font(11.0, Weight::SemiBold, MUTED));
    let tip = match all.len() {
        5.. => format!("Showing 4 of {n} adapters"),
        _ => "Toggle adapters for instant cutover".into(),
    };
    cv.text(1066.0, y + 11.0, At::Right, &tip, Font(11.0, Weight::Regular, MUTED));

    let y = y + 29.0;
    if all.is_empty() {
        let r = Rect::from_min_max(pos2(14.0, y), pos2(1066.0, y + 140.0));
        cv.card(r, 13, SURFACE, Some(over(WHITE, LINE, SURFACE)));
        cv.text(540.0, r.center().y, At::Middle, "No active adapters detected.", Font(13.0, Weight::Regular, MUTED));
        return None;
    }
    let shown = all.len().min(4) as f32;
    let w = (1052.0 - 12.0 * (shown - 1.0)) / shown;
    let mut action = None;
    for (i, a) in all.iter().take(4).enumerate() {
        let r = Rect::from_min_size(pos2(14.0 + i as f32 * (w + 12.0), y), vec2(w, 140.0));
        let enabled = m.flipped.get(&a.info.if_index).copied().unwrap_or(a.config.enabled);
        action = action.or(link_card(cv, r, a, enabled));
    }
    action
}

fn link_card(cv: &mut Canvas, r: Rect, a: &AdapterState, enabled: bool) -> Option<Action> {
    let id = a.info.if_index;
    let live = enabled && a.healthy;
    let accent = kind_colour(a.info.kind);
    let lit = cv.motion.to(("lit", id), f64::from(u8::from(live)), 0.12);
    let share = cv.motion.to(("share", id), if enabled { a.effective_share } else { 0.0 }, 0.16);
    let fill = if enabled { SURFACE } else { DISABLED };
    let plain = over(WHITE, LINE, fill);
    cv.card(r, 13, fill, Some(mix(plain, over(accent, 0.35, BG), lit)));

    let (left, right) = (r.left() + 14.0, r.right() - 14.0);
    let badge = match a.info.kind {
        AdapterKind::WiFi => "WIFI",
        AdapterKind::Cellular => "4G/5G",
        _ => "ETH",
    };
    let tint = mix(INNER, accent, 0.1);
    let b = Rect::from_min_size(
        pos2(left, r.top() + 13.0),
        vec2(cv.width(badge, 10.0, Weight::ExtraBold) + 18.0, 27.0),
    );
    cv.card(b, 8, tint, Some(over(WHITE, LINE, tint)));
    cv.text(b.center().x, b.center().y, At::Middle, badge, Font(10.0, Weight::ExtraBold, accent));

    let (state, colour) = match (enabled, a.healthy, a.latency_ms) {
        (false, ..) => ("Disabled".into(), MUTED),
        (_, false, _) => ("Offline".into(), RED_TEXT),
        (_, _, Some(ms)) => (format!("Online • {ms}ms"), GREEN),
        _ => ("Online".into(), GREEN),
    };
    let x = b.right() + 10.0;
    let room = right - 46.0 - x;
    let state_w = cv.width(&state, 11.0, Weight::SemiBold) + 19.0;
    let fg = if enabled { TEXT } else { MUTED };
    let name_font = Font(13.5, Weight::Bold, fg);
    let w = cv.text_in(x, r.top() + 19.5, At::Left, &a.info.name, name_font, room - state_w);
    cv.dot(x + w + 11.0, r.top() + 19.5, 6.0, colour);
    cv.text(x + w + 19.0, r.top() + 19.5, At::Left, &state, Font(11.0, Weight::SemiBold, colour));
    cv.text_in(x, r.top() + 35.5, At::Left, &a.info.description, Font(11.0, Weight::Regular, MUTED), room);

    let track = Rect::from_center_size(pos2(right - 18.0, r.top() + 26.5), vec2(36.0, 20.0));
    let resp = cv.click(track.expand(6.0), &format!("link {id}"));
    let hover = cv.hover(&resp);
    let on = cv.motion.to(("switch", id), f64::from(u8::from(enabled)), 0.06);
    cv.p.rect_filled(track, 10, c(mix(mix([46, 46, 56], [58, 58, 70], hover), PRIMARY, on)));
    let knob = pos2(track.left() + 10.0 + 16.0 * on as f32, track.center().y);
    cv.p.circle_filled(knob, 7.0, c(mix([190, 190, 200], WHITE, on)));

    let stats = Rect::from_min_max(pos2(left, r.top() + 52.0), pos2(right, r.top() + 95.5));
    cv.card(stats, 9, INNER, Some(plain));
    let unit = (stats.width() - 24.0 - 38.0) / 2.65;
    let x = stats.left() + 12.0;
    for (i, (name, value, colour)) in [
        ("Download", mbps(a.rx_mbps), CYAN),
        ("Upload", mbps(a.tx_mbps), VIOLET),
        ("Flows", a.active_conns.to_string(), TEXT),
    ]
    .into_iter()
    .enumerate()
    {
        let x = x + i as f32 * (unit + 19.0);
        cv.text(x, stats.top() + 14.0, At::Left, name, Font(10.0, Weight::Regular, MUTED));
        let colour = if enabled { colour } else { MUTED };
        cv.text_in(x, stats.top() + 28.5, At::Left, &value, Font(12.5, Weight::Bold, colour), unit);
        if i > 0 {
            cv.vline(x - 10.5, stats.top() + 11.0, stats.top() + 33.0, over(WHITE, LINE, INNER));
        }
    }

    let y = r.top() + 111.0;
    let used = format!("Traffic Share  •  {}", bytes(a.rx_bytes + a.tx_bytes));
    cv.text(left, y, At::Left, &used, Font(11.0, Weight::Regular, MUTED));
    let colour = mix(GREY, accent, lit);
    cv.text(right, y, At::Right, &format!("{share:.0}%"), Font(11.0, Weight::Bold, colour));
    cv.progress(Rect::from_min_max(pos2(left, y + 12.5), pos2(right, y + 17.5)), share / 100.0, INNER, colour);
    resp.clicked().then_some(Action::SetLink(id, !enabled))
}

/// Keeps the apps in the order they were shown in, unless one clearly overtakes another, so rows
/// with similar speeds don't swap places every second.
fn steady(apps: &[AppUsage], order: &mut Vec<String>) -> Vec<AppUsage> {
    let rank = |a: &AppUsage| order.iter().position(|n| *n == a.name);
    let faster = |a: &AppUsage, b: &AppUsage| a.rx_mbps + a.tx_mbps > (b.rx_mbps + b.tx_mbps) * 1.25 + 0.3;
    let above = |a: &AppUsage, b: &AppUsage| match (rank(a), rank(b)) {
        (Some(ra), Some(rb)) if ra < rb => !faster(b, a),
        (Some(_), Some(_)) => faster(a, b),
        _ => false, // a newly listed app keeps the place the engine gave it
    };
    let mut out = apps.to_vec();
    for i in 1..out.len() {
        for j in (1..=i).rev() {
            if !above(&out[j], &out[j - 1]) {
                break;
            }
            out.swap(j, j - 1);
        }
    }
    *order = out.iter().map(|a| a.name.clone()).collect();
    out
}

fn top_apps(cv: &Canvas, m: &Model, order: &mut Vec<String>, r: Rect) {
    let line = over(WHITE, LINE, SURFACE);
    cv.card(r, 13, SURFACE, Some(line));
    let y = r.top();
    cv.text(28.0, y + 19.0, At::Left, "Top Apps", Font(13.5, Weight::Bold, TEXT));
    let adapters = &m.status.links.adapters;
    let mut x = 1052.0;
    for a in adapters.iter().take(6).rev() {
        x -= cv.text_in(x, y + 18.5, At::Right, &a.info.name, Font(11.0, Weight::Regular, MUTED), 140.0) + 8.5;
        cv.dot(x, y + 18.5, 7.0, kind_colour(a.info.kind));
        x -= 13.5;
    }
    const RIGHT: f32 = 1042.0;
    let columns = [38.0, 341.5, 516.5];
    for (x, name) in columns.into_iter().zip(["APP", "DOWNLOAD", "UPLOAD"]) {
        cv.text(x, y + 39.5, At::Left, name, Font(10.0, Weight::Bold, MUTED));
    }
    cv.text(RIGHT, y + 39.5, At::Right, "ADAPTER SHARE", Font(10.0, Weight::Bold, MUTED));
    cv.hline(28.0, 1052.0, y + 51.0, line);
    let apps = steady(&m.status.apps, order);
    if apps.is_empty() {
        let text = "Waiting for application network traffic...";
        cv.text(38.0, y + 77.0, At::Left, text, Font(12.0, Weight::Regular, MUTED));
    }
    for (i, a) in apps.iter().enumerate() {
        let y = y + 75.0 + 37.3 * i as f32;
        if y + 14.0 > r.bottom() {
            break;
        }
        if i > 0 {
            cv.hline(38.0, RIGHT, y - 18.6, over(WHITE, 0.055, SURFACE));
        }
        let icon = Rect::from_center_size(pos2(49.0, y), Vec2::splat(22.0));
        match m.icons.get(&a.path).and_then(Option::as_ref) {
            Some(t) => cv.image(t, icon.shrink(1.0)),
            None => {
                cv.card(icon, 7, SURFACE2, Some(over(WHITE, LINE, SURFACE2)));
                let initial = a.name.chars().next().unwrap_or('?').to_uppercase().to_string();
                cv.text(49.0, y, At::Middle, &initial, Font(10.5, Weight::ExtraBold, CYAN));
            }
        }
        cv.text_in(69.5, y, At::Left, &a.name, Font(12.5, Weight::SemiBold, TEXT), 260.0);
        cv.text(columns[1], y, At::Left, &format!("↓ {}", mbps(a.rx_mbps)), Font(12.0, Weight::Bold, CYAN));
        cv.text(columns[2], y, At::Left, &format!("↑ {}", mbps(a.tx_mbps)), Font(12.0, Weight::SemiBold, VIOLET));
        let parts: Vec<_> = a
            .links
            .iter()
            .map(|(link, pct)| {
                let kind = adapters.iter().find(|x| x.info.if_index == *link).map(|x| x.info.kind);
                (kind_colour(kind.unwrap_or_default()), *pct)
            })
            .collect();
        const BAR_W: f32 = 14.0 * 5.0 + 13.0 * 3.0;
        for (k, colour) in segments(&parts).into_iter().enumerate() {
            let at = pos2(RIGHT - BAR_W + 8.0 * k as f32, y - 6.5);
            cv.p.rect_filled(Rect::from_min_size(at, vec2(5.0, 13.0)), 2, c(colour));
        }
        let mut x = RIGHT - BAR_W - 10.0;
        for (colour, pct) in parts.iter().rev() {
            x -= cv.text(x, y, At::Right, &format!("{pct:.0}%"), Font(11.0, Weight::Bold, *colour)) + 6.0;
        }
    }
}

/// Splits the 14 bars between the links; every link that carries anything gets at least one.
fn segments(parts: &[(Rgb, f64)]) -> [Rgb; 14] {
    let mut out = [[34, 34, 40]; 14];
    let mut n = 0usize;
    for (i, (colour, pct)) in parts.iter().enumerate() {
        let mut take = (pct / 100.0 * 14.0).round() as usize;
        if *pct > 0.0 {
            // Leave room for the links still to come.
            take = take.clamp(1, (14 - n).saturating_sub(parts.len() - i - 1).max(1));
        }
        if i + 1 == parts.len() && n + take > 0 {
            take = 14; // the last link fills up what rounding left over
        }
        for slot in out.iter_mut().skip(n).take(take) {
            *slot = *colour;
            n += 1;
        }
    }
    out
}

fn update_screen(cv: &mut Canvas, m: &Model) -> Option<Action> {
    let newer = |v: &str| format!("Updating to NetCombine {v}");
    let (title, sub, colour, bar) = match &m.update {
        Update::None | Update::Checking => {
            let now = concat!("NetCombine ", env!("CARGO_PKG_VERSION"));
            ("Checking for updates…".into(), now.to_string(), MUTED, None)
        }
        Update::Downloading { version, part } => {
            (newer(version), format!("Downloading… {:.0}%", part * 100.0), MUTED, Some(*part))
        }
        Update::Installing { version } => {
            (newer(version), "Installing… NetCombine will restart in a moment.".into(), MUTED, Some(1.0))
        }
        Update::Failed { version, why } => (
            format!("NetCombine {version} is required"),
            format!("The update couldn't be installed: {}", sentence(why)),
            RED_TEXT,
            None,
        ),
    };
    cv.image(m.logo, Rect::from_center_size(pos2(540.0, 246.0), Vec2::splat(64.0)));
    cv.text(540.0, 308.0, At::Middle, &title, Font(20.0, Weight::Bold, TEXT));
    let g = cv.galley(&sub, Font(13.0, Weight::Regular, colour), 520.0, 3);
    let bottom = 328.0 + g.size().y;
    cv.p.galley(pos2(540.0 - g.size().x / 2.0, 328.0), g, Color32::WHITE);
    if let Some(part) = bar {
        let r = Rect::from_min_size(pos2(360.0, bottom + 18.0), vec2(360.0, 6.0));
        cv.progress(r, part, SURFACE2, CYAN);
    }
    if matches!(m.update, Update::Failed { .. }) {
        let right = 540.0 + cv.button_width("Try again") / 2.0;
        return cv.button(right, bottom + 20.0, "Try again", PRIMARY, true).then_some(Action::RetryUpdate);
    }
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn numbers_read_well() {
        assert_eq!([0.0, 0.04, 3.12, 9.96, 484.4].map(mbps), ["0 Mbps", "0 Mbps", "3.1 Mbps", "10 Mbps", "484 Mbps"]);
        assert_eq!([5, 1536, 150 << 20, 3 << 30].map(bytes), ["5 B", "1.5 KB", "150 MB", "3.0 GB"]);
        assert_eq!([9, 725, 11220].map(|s| duration(Duration::from_secs(s))), ["9s", "12m 05s", "3h 07m"]);
        assert_eq!(sentence("no links"), "No links");
    }

    #[test]
    fn apps_swap_only_when_clearly_faster() {
        let app = |n: &str, v| AppUsage { name: n.into(), rx_mbps: v, ..Default::default() };
        let names = |v: &[AppUsage]| v.iter().map(|a| a.name.clone()).collect::<Vec<_>>();
        let mut order = Vec::new();
        assert_eq!(names(&steady(&[app("a", 10.0), app("b", 9.0)], &mut order)), ["a", "b"]);
        assert_eq!(names(&steady(&[app("b", 11.0), app("a", 10.0)], &mut order)), ["a", "b"]);
        assert_eq!(names(&steady(&[app("b", 20.0), app("a", 10.0)], &mut order)), ["b", "a"]);
    }

    #[test]
    fn every_link_gets_a_bar() {
        let s = segments(&[(CYAN, 99.0), (GREEN, 1.0)]);
        assert_eq!((s[12], s[13]), (CYAN, GREEN));
        let s = segments(&[(CYAN, 58.0), (GREEN, 42.0)]);
        assert_eq!((s[7], s[8]), (CYAN, GREEN));
        assert_eq!(segments(&[]), [[34, 34, 40]; 14]);
    }
}
