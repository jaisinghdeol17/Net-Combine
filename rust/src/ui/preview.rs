//! Draws the windows into pictures, to check how they look without opening them.
//! `NETCOMBINE_PREVIEW=<folder> cargo test --lib preview -- --ignored`
use super::dashboard::{Memory, Model, Update};
use super::setup::{Choices, Page, Step};
use super::*;
use crate::apps::AppUsage;
use crate::balancer::Snapshot;
use crate::engine::{Phase, Status};
use crate::model::{AdapterConfig, AdapterInfo, AdapterState, Mode};
use eframe::egui::{Event, PointerButton, RawInput};
use eframe::egui_wgpu::{Renderer, RendererOptions, ScreenDescriptor};
use std::path::Path;
use std::time::{Duration, Instant};

const SCALE: f32 = 1.5;

type First = Arc<std::sync::Mutex<Option<eframe::egui::TexturesDelta>>>;

fn link(id: u32, name: &str, about: &str, kind: AdapterKind, ms: Option<u32>, rates: [f64; 3], conns: i64) -> AdapterState {
    AdapterState {
        info: AdapterInfo { if_index: id, name: name.into(), description: about.into(), kind, up: true, ..Default::default() },
        config: AdapterConfig { enabled: ms.is_some() },
        healthy: ms.is_some(),
        latency_ms: ms,
        rx_mbps: rates[0],
        tx_mbps: rates[1],
        effective_share: rates[2],
        rx_bytes: (rates[0] * 2e7) as u64,
        active_conns: conns,
        ..Default::default()
    }
}

fn status(running: bool) -> Status {
    let k = if running { 1.0 } else { 0.0 };
    let adapters = vec![
        link(7, "Ethernet", "Realtek PCIe 2.5GbE Family Controller", AdapterKind::Ethernet, Some(9), [182.4 * k, 21.7 * k, 61.0 * k], 38),
        link(12, "Wi-Fi", "Intel(R) Wi-Fi 6E AX211 160MHz", AdapterKind::WiFi, Some(23), [117.9 * k, 12.3 * k, 39.0 * k], 24),
        link(19, "Phone USB", "Remote NDIS based Internet Sharing Device", AdapterKind::Cellular, None, [0.0; 3], 0),
    ];
    let app = |name: &str, rx, tx, links: &[(u32, f64)]| AppUsage {
        name: name.into(),
        rx_mbps: rx,
        tx_mbps: tx,
        links: links.to_vec(),
        ..Default::default()
    };
    Status {
        phase: if running { Phase::Running(Instant::now() - Duration::from_secs(1520)) } else { Phase::Stopped },
        elevated: true,
        last_error: String::new(),
        mode: Mode::Auto,
        links: Snapshot { adapters, rx_mbps: 300.3 * k, tx_mbps: 34.0 * k, active_conns: 62, active_links: 2, ..Default::default() },
        apps: if running {
            vec![
                app("Chrome", 164.2, 6.1, &[(7, 58.0), (12, 42.0)]),
                app("Steam", 121.5, 1.2, &[(7, 66.0), (12, 34.0)]),
                app("Discord", 2.4, 1.9, &[(12, 100.0)]),
            ]
        } else {
            Vec::new()
        },
    }
}

/// Runs a few frames of `draw` and returns the last one as shapes.
fn frames(ctx: &Context, size: Vec2, seconds: f64, events: &[Event], mut draw: impl FnMut(&mut Ui)) -> eframe::egui::FullOutput {
    let mut out = eframe::egui::FullOutput::default();
    let n = (seconds * 60.0) as usize + 3;
    for i in 0..n {
        let input = RawInput {
            screen_rect: Some(Rect::from_min_size(Pos2::ZERO, size)),
            time: Some(i as f64 / 60.0),
            predicted_dt: 1.0 / 60.0,
            focused: true,
            events: if i == n - 2 { events.to_vec() } else { Vec::new() },
            ..Default::default()
        };
        out.append(ctx.run_ui(input, &mut draw));
    }
    out
}

fn context() -> (Context, TextureHandle) {
    let ctx = Context::default();
    ctx.set_pixels_per_point(SCALE);
    prepare(&ctx);
    // Fonts are available from the first frame on.
    let first = ctx.run_ui(RawInput::default(), |_| {});
    ctx.data_mut(|d| d.insert_temp(Id::unique("first"), Arc::new(std::sync::Mutex::new(Some(first.textures_delta))) as First));
    let l = logo(&ctx);
    (ctx, l)
}

fn save(path: &Path, ctx: &Context, size: Vec2, mut out: eframe::egui::FullOutput) {
    let first = ctx.data(|d| d.get_temp::<First>(Id::unique("first"))).and_then(|f| f.lock().unwrap().take());
    if let Some(mut f) = first {
        f.append(std::mem::take(&mut out.textures_delta));
        out.textures_delta = f;
    }
    let (w, h) = ((size.x * SCALE) as u32, (size.y * SCALE) as u32);
    let instance = wgpu::Instance::new(wgpu::InstanceDescriptor::new_without_display_handle());
    let adapter = pollster::block_on(instance.request_adapter(&Default::default())).unwrap();
    let (device, queue) = pollster::block_on(adapter.request_device(&Default::default())).unwrap();
    let format = wgpu::TextureFormat::Rgba8Unorm;
    let mut renderer = Renderer::new(&device, format, RendererOptions::default());
    for (id, deltas) in &out.textures_delta.set {
        for delta in deltas {
            renderer.update_texture(&device, &queue, *id, delta);
        }
    }
    let texture = device.create_texture(&wgpu::TextureDescriptor {
        label: None,
        size: wgpu::Extent3d { width: w, height: h, depth_or_array_layers: 1 },
        mip_level_count: 1,
        sample_count: 1,
        dimension: wgpu::TextureDimension::D2,
        format,
        usage: wgpu::TextureUsages::RENDER_ATTACHMENT | wgpu::TextureUsages::COPY_SRC,
        view_formats: &[],
    });
    let view = texture.create_view(&Default::default());
    let jobs = ctx.tessellate(std::mem::take(&mut out.shapes), SCALE);
    let screen = ScreenDescriptor { size_in_pixels: [w, h], pixels_per_point: SCALE };
    let mut enc = device.create_command_encoder(&Default::default());
    renderer.update_buffers(&device, &queue, &mut enc, &jobs, &screen);
    {
        let attachment = wgpu::RenderPassColorAttachment {
            view: &view,
            depth_slice: None,
            resolve_target: None,
            ops: wgpu::Operations { load: wgpu::LoadOp::Clear(wgpu::Color::BLACK), store: wgpu::StoreOp::Store },
        };
        let mut pass = enc
            .begin_render_pass(&wgpu::RenderPassDescriptor { color_attachments: &[Some(attachment)], ..Default::default() })
            .forget_lifetime();
        renderer.render(&mut pass, &jobs, &screen);
    }
    out.textures_delta.clear();
    let row = (w * 4).next_multiple_of(256);
    let buffer = device.create_buffer(&wgpu::BufferDescriptor {
        label: None,
        size: u64::from(row * h),
        usage: wgpu::BufferUsages::COPY_DST | wgpu::BufferUsages::MAP_READ,
        mapped_at_creation: false,
    });
    enc.copy_texture_to_buffer(
        texture.as_image_copy(),
        wgpu::TexelCopyBufferInfo {
            buffer: &buffer,
            layout: wgpu::TexelCopyBufferLayout { offset: 0, bytes_per_row: Some(row), rows_per_image: None },
        },
        texture.size(),
    );
    queue.submit([enc.finish()]);
    buffer.slice(..).map_async(wgpu::MapMode::Read, |r| r.unwrap());
    device.poll(wgpu::PollType::wait_indefinitely()).unwrap();
    let data = buffer.slice(..).get_mapped_range().unwrap();
    let pixels: Vec<u8> = data.chunks(row as usize).flat_map(|r| r[..w as usize * 4].to_vec()).collect();
    let mut png = png::Encoder::new(std::fs::File::create(path).unwrap(), w, h);
    png.set_color(png::ColorType::Rgba);
    png.set_depth(png::BitDepth::Eight);
    png.write_header().unwrap().write_image_data(&pixels).unwrap();
}

struct Scene {
    status: Status,
    error: &'static str,
    connecting: bool,
    update: Update,
}

fn scene(status: Status) -> Scene {
    Scene { status, error: "", connecting: false, update: Update::None }
}

const MAIN: Vec2 = vec2(1080.0, 582.0);

fn show(ui: &mut Ui, s: &Scene, logo: &TextureHandle, memory: &mut Memory) -> Option<dashboard::Action> {
    let model = Model {
        status: &s.status,
        peak_rx: 354.4,
        peak_tx: 44.2,
        error: s.error,
        connecting: s.connecting,
        elevating: false,
        update: &s.update,
        flipped: &HashMap::new(),
        icons: &HashMap::new(),
        logo,
    };
    dashboard::draw(ui, &model, memory)
}

#[test]
#[ignore = "needs a graphics card and NETCOMBINE_PREVIEW"]
fn preview() {
    let dir = std::path::PathBuf::from(std::env::var("NETCOMBINE_PREVIEW").expect("a folder"));
    let mut plain = status(false);
    plain.elevated = false;
    let mut broken = status(true);
    broken.last_error = "the virtual adapter stopped answering".into();
    let version = "1.0.4".to_string();
    let why = "download incomplete (3 of 10 bytes)".to_string();
    for (name, s, secs) in [
        ("ready", scene(status(false)), 1.0),
        ("no-admin", scene(plain), 0.5),
        ("connecting", Scene { connecting: true, ..scene(status(false)) }, 1.0),
        ("start-error", Scene { error: "no internet link answers", ..scene(status(false)) }, 1.0),
        ("dashboard", scene(status(true)), 1.0),
        ("dashboard-error", scene(broken), 1.0),
        ("update", Scene { update: Update::Downloading { version: version.clone(), part: 0.4 }, ..scene(status(false)) }, 0.5),
        ("update-failed", Scene { update: Update::Failed { version, why }, ..scene(status(false)) }, 0.5),
    ] {
        let (ctx, logo) = context();
        let mut memory = Memory::default();
        let out = frames(&ctx, MAIN, secs, &[], |ui| _ = show(ui, &s, &logo, &mut memory));
        save(&dir.join(format!("{name}.png")), &ctx, MAIN, out);
    }
    let size = vec2(540.0, 408.0);
    for (name, uninstall, step) in [
        ("setup", false, Step::Ready),
        ("setup-working", false, Step::Working(0.58, "Installing network driver library (wintun.dll)...".into())),
        ("setup-done", false, Step::Done),
        ("setup-failed", false, Step::Failed("write C:\\Program Files\\NetCombine\\NetCombine.exe: Access is denied.".into())),
        ("uninstall", true, Step::Ready),
    ] {
        let (ctx, logo) = context();
        let (mut motion, mut choices) = (Motion::default(), Choices { desktop: true, start_menu: false, launch: true });
        let page = Page { uninstall, dir: r"C:\Program Files\NetCombine", step: &step, logo: &logo };
        let out = frames(&ctx, size, 0.3, &[], |ui| _ = setup::draw(ui, &page, &mut choices, &mut motion));
        save(&dir.join(format!("{name}.png")), &ctx, size, out);
    }
}

/// Clicks at a point of the main window and returns what happens.
fn click(s: &Scene, x: f32, y: f32) -> Option<dashboard::Action> {
    let (ctx, logo) = context();
    let mut memory = Memory::default();
    let at = pos2(x, y);
    let button = |pressed| Event::PointerButton { pos: at, button: PointerButton::Primary, pressed, modifiers: Default::default() };
    let mut action = None;
    let mut out = frames(&ctx, MAIN, 0.2, &[Event::PointerMoved(at), button(true), button(false)], |ui| {
        action = action.or(show(ui, s, &logo, &mut memory));
    });
    out.textures_delta.clear();
    let first = ctx.data(|d| d.get_temp::<First>(Id::unique("first"))).unwrap();
    first.lock().unwrap().take().unwrap().clear();
    action
}

#[test]
fn every_button_works() {
    use dashboard::Action::*;
    let (off, on) = (scene(status(false)), scene(status(true)));
    assert_eq!(click(&off, 540.0, 240.0), Some(Toggle));
    assert_eq!(click(&off, 440.0, 140.0), None, "beside the round button");
    assert_eq!(click(&off, 1055.0, 19.0), Some(Hide));
    assert_eq!(click(&off, 1017.0, 19.0), Some(Minimize));
    assert_eq!(click(&on, 430.0, 80.0), Some(Toggle));
    assert_eq!(click(&on, 380.0, 143.0), Some(SetMode(Mode::Equal)));
    assert_eq!(click(&on, 455.0, 143.0), None, "Auto is already on");
    assert_eq!(click(&on, 325.0, 237.0), Some(SetLink(7, false)));
    assert_eq!(click(&on, 1034.0, 237.0), Some(SetLink(19, true)));
    let mut plain = status(false);
    plain.elevated = false;
    assert_eq!(click(&scene(plain.clone()), 540.0, 220.0), None, "GO needs administrator rights");
    let blocked = Scene { update: Update::Checking, ..scene(status(false)) };
    assert_eq!(click(&blocked, 540.0, 240.0), None, "nothing works during an update");
}
