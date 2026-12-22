//! The NetCombine window. Everything is drawn at fixed positions: the windows never change size.
pub mod app;
pub mod dashboard;
pub mod setup;

use crate::model::AdapterKind;
use eframe::egui::text::{LayoutJob, TextFormat, TextWrapping};
use eframe::egui::{
    Color32, ColorImage, Context, CornerRadius, FontData, FontDefinitions, FontFamily, FontId, Id, Painter,
    Pos2, Rect, Response, Sense, Shape, Stroke, StrokeKind, TextureHandle, TextureOptions, Ui, Vec2, pos2, vec2,
};
use std::collections::HashMap;
use std::sync::Arc;

type Rgb = [u8; 3];

pub const BG: Rgb = [6, 6, 8];
const BAR: Rgb = [11, 11, 14];
const SURFACE: Rgb = [16, 16, 20];
const SURFACE2: Rgb = [26, 26, 32];
const INNER: Rgb = [10, 10, 13];
const DISABLED: Rgb = [9, 9, 11];
const TEXT: Rgb = [244, 244, 246];
const MUTED: Rgb = [146, 146, 158];
const WHITE: Rgb = [255, 255, 255];
const CYAN: Rgb = [56, 189, 248];
const VIOLET: Rgb = [167, 139, 250];
const GREEN: Rgb = [34, 197, 94];
const AMBER: Rgb = [245, 158, 11];
const AMBER_BUTTON: Rgb = [217, 119, 6];
const RED: Rgb = [220, 38, 38];
const RED_TEXT: Rgb = [248, 113, 113];
const PRIMARY: Rgb = [37, 99, 235];
const GREY: Rgb = [113, 113, 122];
/// The thin line around cards.
const LINE: f64 = 26.0 / 255.0;

fn c(rgb: Rgb) -> Color32 {
    Color32::from_rgb(rgb[0], rgb[1], rgb[2])
}

/// `top` seen through at `alpha` (0..1) over `base`, mixed the way light mixes.
fn over(top: Rgb, alpha: f64, base: Rgb) -> Rgb {
    let lin = |v: u8| (f64::from(v) / 255.0).powf(2.2);
    let a = alpha.clamp(0.0, 1.0);
    std::array::from_fn(|i| ((lin(top[i]) * a + lin(base[i]) * (1.0 - a)).powf(1.0 / 2.2) * 255.0).round() as u8)
}

fn mix(a: Rgb, b: Rgb, t: f64) -> Rgb {
    let t = t.clamp(0.0, 1.0);
    std::array::from_fn(|i| (f64::from(a[i]) + (f64::from(b[i]) - f64::from(a[i])) * t).round() as u8)
}

fn kind_colour(k: AdapterKind) -> Rgb {
    match k {
        AdapterKind::Ethernet => CYAN,
        AdapterKind::WiFi => GREEN,
        AdapterKind::Cellular => AMBER,
        AdapterKind::Other => VIOLET,
    }
}

#[derive(Clone, Copy)]
enum Weight {
    Regular,
    Medium,
    SemiBold,
    Bold,
    ExtraBold,
}

const FONTS: [(&str, &[u8]); 5] = [
    ("Regular", include_bytes!("../../assets/fonts/Inter-Regular.ttf")),
    ("Medium", include_bytes!("../../assets/fonts/Inter-Medium.ttf")),
    ("SemiBold", include_bytes!("../../assets/fonts/Inter-SemiBold.ttf")),
    ("Bold", include_bytes!("../../assets/fonts/Inter-Bold.ttf")),
    ("ExtraBold", include_bytes!("../../assets/fonts/Inter-ExtraBold.ttf")),
];

/// Loads the fonts. Call once before drawing.
pub fn prepare(ctx: &Context) {
    let mut f = FontDefinitions::empty();
    for (name, data) in FONTS {
        f.font_data.insert(name.into(), Arc::new(FontData::from_static(data)));
        f.families.insert(FontFamily::Name(name.into()), vec![name.into()]);
    }
    for family in [FontFamily::Proportional, FontFamily::Monospace] {
        f.families.insert(family, vec!["Regular".into()]);
    }
    ctx.set_fonts(f);
}

pub fn logo(ctx: &Context) -> TextureHandle {
    const SIZE: usize = 128;
    let image = ColorImage::from_rgba_unmultiplied([SIZE, SIZE], &crate::logo::render(SIZE));
    ctx.load_texture("logo", image, TextureOptions::LINEAR.with_mipmap_mode(Some(eframe::egui::TextureFilter::Linear)))
}

/// Eases values towards their targets. Asks for another frame only while something still moves,
/// so a still window costs nothing.
#[derive(Default)]
pub struct Motion {
    values: HashMap<Id, f64>,
    step: f64,
    moving: bool,
}

impl Motion {
    fn begin(&mut self, ctx: &Context) {
        self.step = f64::from(ctx.input(|i| i.unstable_dt)).clamp(0.0, 1.0 / 30.0);
        self.moving = false;
    }

    /// Moves a value towards `target`, covering most of the way in `time` seconds. A value seen
    /// for the first time starts at its target.
    fn to(&mut self, id: impl std::hash::Hash + std::fmt::Debug, target: f64, time: f64) -> f64 {
        let v = self.values.entry(Id::unique(id)).or_insert(target);
        if *v != target {
            *v += (target - *v) * (1.0 - (-self.step / time).exp());
            if (target - *v).abs() <= 0.001 * target.abs().max(1.0) {
                *v = target;
            } else {
                self.moving = true;
            }
        }
        *v
    }

    fn set(&mut self, id: impl std::hash::Hash + std::fmt::Debug, value: f64) {
        self.values.insert(Id::unique(id), value);
    }
}

/// Draws and handles clicks.
struct Canvas<'a> {
    ui: &'a mut Ui,
    p: Painter,
    motion: &'a mut Motion,
}

/// Where the given x coordinate is on a piece of text.
#[derive(Clone, Copy)]
enum At {
    Left,
    Middle,
    Right,
}

struct Font(f32, Weight, Rgb);

impl<'a> Canvas<'a> {
    fn new(ui: &'a mut Ui, motion: &'a mut Motion) -> Self {
        let p = ui.painter().clone();
        Self { ui, p, motion }
    }

    fn galley(&self, s: &str, Font(size, weight, colour): Font, width: f32, rows: usize) -> Arc<eframe::egui::Galley> {
        let font_id = FontId::new(size, FontFamily::Name(FONTS[weight as usize].0.into()));
        let mut job = LayoutJob::single_section(s.to_owned(), TextFormat { font_id, color: c(colour), ..Default::default() });
        job.wrap = TextWrapping { max_width: width, max_rows: rows, break_anywhere: rows == 1, ..Default::default() };
        self.p.layout_job(job)
    }

    /// One line of text, vertically centred on `y` and cut with "…" at `width`. Returns its width.
    fn text_in(&self, x: f32, y: f32, at: At, s: &str, font: Font, width: f32) -> f32 {
        let g = self.galley(s, font, width.max(1.0), 1);
        let w = g.size().x;
        let left = match at {
            At::Left => x,
            At::Middle => x - w / 2.0,
            At::Right => x - w,
        };
        self.p.galley(pos2(left, y - g.size().y / 2.0), g, Color32::WHITE);
        w
    }

    fn text(&self, x: f32, y: f32, at: At, s: &str, font: Font) -> f32 {
        self.text_in(x, y, at, s, font, f32::INFINITY)
    }

    fn width(&self, s: &str, size: f32, weight: Weight) -> f32 {
        self.galley(s, Font(size, weight, TEXT), f32::INFINITY, 1).size().x
    }

    /// Several lines of text from `top` down. Returns their height.
    fn paragraph(&self, x: f32, top: f32, s: &str, font: Font, width: f32, rows: usize) -> f32 {
        let g = self.galley(s, font, width, rows);
        let h = g.size().y;
        self.p.galley(pos2(x, top), g, Color32::WHITE);
        h
    }

    fn card(&self, r: Rect, radius: u8, fill: Rgb, line: Option<Rgb>) {
        let radius = CornerRadius::same(radius);
        self.p.rect_filled(r, radius, c(fill));
        if let Some(l) = line {
            self.p.rect_stroke(r, radius, Stroke::new(1.0 / self.p.pixels_per_point().max(1.0), c(l)), StrokeKind::Inside);
        }
    }

    fn dot(&self, x: f32, y: f32, size: f32, colour: Rgb) {
        self.p.circle_filled(pos2(x, y), size / 2.0, c(colour));
    }

    fn ring(&self, centre: Pos2, r: f32, width: f32, colour: Rgb) {
        self.p.circle_stroke(centre, r, Stroke::new(width, c(colour)));
    }

    fn hline(&self, x0: f32, x1: f32, y: f32, colour: Rgb) {
        self.p.hline(x0..=x1, y, Stroke::new(1.0 / self.p.pixels_per_point().max(1.0), c(colour)));
    }

    fn vline(&self, x: f32, y0: f32, y1: f32, colour: Rgb) {
        self.p.vline(x, y0..=y1, Stroke::new(1.0 / self.p.pixels_per_point().max(1.0), c(colour)));
    }

    fn lines(&self, points: &[Vec2], origin: Pos2, width: f32, colour: Rgb) {
        self.p.add(Shape::line(points.iter().map(|v| origin + *v).collect(), Stroke::new(width, c(colour))));
    }

    fn image(&self, t: &TextureHandle, r: Rect) {
        self.p.image(t.id(), r, Rect::from_min_max(pos2(0.0, 0.0), pos2(1.0, 1.0)), Color32::WHITE);
    }

    fn click(&mut self, r: Rect, id: &str) -> Response {
        self.ui.interact(r, Id::unique(id), Sense::click())
    }

    /// How strongly to show that the mouse is over something, easing in and out.
    fn hover(&mut self, r: &Response) -> f64 {
        self.motion.to((r.id, "hover"), f64::from(u8::from(r.hovered() || r.has_focus())), 0.07)
    }

    const BUTTON_H: f32 = 31.0;

    fn button_width(&self, label: &str) -> f32 {
        self.width(label, 12.0, Weight::Bold) + 28.0
    }

    /// A button with its top right corner at `(right, top)`. Returns whether it was clicked.
    fn button(&mut self, right: f32, top: f32, label: &str, fill: Rgb, on: bool) -> bool {
        let w = self.button_width(label);
        let r = Rect::from_min_size(pos2(right - w, top), vec2(w, Self::BUTTON_H));
        let id = format!("button {label}");
        let resp = self.click(r, &id);
        let hover = if on { self.hover(&resp) } else { 0.0 };
        let (mut fill, mut fg) = (mix(fill, fill.map(|v| v.saturating_add(16)), hover), WHITE);
        if !on {
            (fill, fg) = (over(fill, 0.43, SURFACE), over(WHITE, 0.55, SURFACE));
        }
        self.card(r, 9, fill, Some(over(WHITE, LINE, fill)));
        self.text(r.center().x, r.center().y, At::Middle, label, Font(12.0, Weight::Bold, fg));
        on && resp.clicked()
    }

    fn progress(&self, r: Rect, part: f64, track: Rgb, fill: Rgb) {
        let radius = CornerRadius::same((r.height() / 2.0).round() as u8);
        self.p.rect_filled(r, radius, c(track));
        if part > 0.0 {
            let w = (r.width() * part.min(1.0) as f32).max(r.height());
            self.p.rect_filled(Rect::from_min_size(r.min, vec2(w, r.height())), radius, c(fill));
        }
    }

    /// The bar at the top of a window: moves it, minimizes it and closes it.
    fn title_bar(&mut self, logo: &TextureHandle, logo_size: f32) -> Option<TitleButton> {
        use eframe::egui::ViewportCommand;
        let full = self.ui.max_rect();
        let bar = Rect::from_min_size(full.min, vec2(full.width(), 38.0));
        self.p.rect_filled(bar, 0, c(BAR));
        self.hline(bar.left(), bar.right(), bar.bottom() + 0.5, over(WHITE, LINE, BG));
        self.image(logo, Rect::from_center_size(pos2(14.0 + logo_size / 2.0, 19.0), Vec2::splat(logo_size)));
        let grip = Rect::from_min_max(bar.min, pos2(bar.right() - 84.0, bar.bottom()));
        if self.ui.interact(grip, Id::unique("title bar"), Sense::drag()).drag_started() {
            self.ui.ctx().send_viewport_cmd(ViewportCommand::StartDrag);
        }
        let mut pressed = None;
        for (right, id, hot, fg_hot) in
            [(46.0, TitleButton::Minimize, SURFACE2, TEXT), (8.0, TitleButton::Close, [185, 28, 28], WHITE)]
        {
            let r = Rect::from_min_size(pos2(bar.right() - right - 34.0, 6.0), vec2(34.0, 26.0));
            let resp = self.click(r, if id == TitleButton::Close { "close" } else { "minimize" });
            let hover = self.hover(&resp);
            self.p.rect_filled(r, 6, c(mix(BAR, hot, hover)));
            let (m, fg) = (r.center(), mix(MUTED, fg_hot, hover));
            if id == TitleButton::Close {
                self.lines(&[vec2(-4.5, -4.5), vec2(4.5, 4.5)], m, 1.3, fg);
                self.lines(&[vec2(4.5, -4.5), vec2(-4.5, 4.5)], m, 1.3, fg);
            } else {
                self.lines(&[vec2(-5.0, 0.0), vec2(5.0, 0.0)], m, 1.3, fg);
            }
            if resp.clicked() {
                pressed = Some(id);
            }
        }
        pressed
    }
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum TitleButton {
    Minimize,
    Close,
}

/// "1 link" or "3 links".
fn count(n: usize, one: &str, many: &str) -> String {
    format!("{n} {}", if n == 1 { one } else { many })
}

/// Engine messages start in lower case; on screen they are sentences.
fn sentence(s: &str) -> String {
    let mut ch = s.chars();
    ch.next().map(|f| f.to_uppercase().chain(ch).collect()).unwrap_or_default()
}

/// Options shared by the main window and Setup: fixed size, own title bar.
fn window(title: &str, size: [f32; 2]) -> eframe::NativeOptions {
    use eframe::egui_wgpu::{WgpuConfiguration, WgpuSetup, WgpuSetupCreateNew};
    // A few flat shapes need neither the fast graphics card nor memory set aside for games.
    let mut gpu = WgpuSetupCreateNew::without_display_handle();
    gpu.power_preference = wgpu::PowerPreference::LowPower;
    let device = gpu.device_descriptor.clone();
    gpu.device_descriptor = Arc::new(move |a| wgpu::DeviceDescriptor {
        memory_hints: wgpu::MemoryHints::MemoryUsage,
        ..device(a)
    });
    let icon = eframe::egui::IconData { rgba: crate::logo::render(64), width: 64, height: 64 };
    eframe::NativeOptions {
        viewport: eframe::egui::ViewportBuilder::default()
            .with_title(title)
            .with_icon(icon)
            .with_decorations(false)
            .with_resizable(false)
            .with_maximize_button(false)
            .with_drag_and_drop(false)
            .with_inner_size(size),
        centered: true,
        wgpu_options: WgpuConfiguration { wgpu_setup: WgpuSetup::CreateNew(gpu), ..Default::default() },
        ..Default::default()
    }
}

fn window_handle(cc: &eframe::CreationContext<'_>) -> crate::win::window::Window {
    use raw_window_handle::{HasWindowHandle, RawWindowHandle};
    match cc.window_handle().map(|h| h.as_raw()) {
        Ok(RawWindowHandle::Win32(h)) => crate::win::window::Window(h.hwnd.get()),
        _ => Default::default(),
    }
}

#[cfg(test)]
pub mod preview;
