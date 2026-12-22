//! Opens a window and runs an app in it: passes input to egui, draws when something changed and
//! puts the picture on the screen.
use super::paint::Painter;
use crate::win::window::Window as Handle;
use egui::{Context, Ui, ViewportBuilder, ViewportId, ViewportInfo};
use raw_window_handle::{HasWindowHandle, RawWindowHandle};
use std::time::{Duration, Instant};
use winit::application::ApplicationHandler;
use winit::dpi::PhysicalPosition;
use winit::event::{StartCause, WindowEvent};
use winit::event_loop::{ActiveEventLoop, ControlFlow, EventLoop};
use winit::window::{Window, WindowId};

/// 60 pictures a second look smooth; a mouse can report ten times as often.
const FRAME: Duration = Duration::from_micros(16_600);

pub trait App {
    fn ui(&mut self, ui: &mut Ui);
    /// The user or Windows wants to close the window. Returns whether it may close.
    fn may_close(&mut self) -> bool;
}

struct Open<A> {
    window: Window,
    handle: Handle,
    input: egui_winit::State,
    info: ViewportInfo,
    painter: Painter,
    app: A,
}

struct Host<A, F> {
    ctx: Context,
    builder: ViewportBuilder,
    make: Option<F>,
    open: Option<Open<A>>,
    /// When to draw next.
    due: Option<Instant>,
    last: Instant,
    error: Option<String>,
}

/// Runs until the window is closed. `make` creates the app once there is a window; a window that
/// starts hidden is shown by `ViewportCommand::Visible`.
pub fn run<A: App>(
    builder: ViewportBuilder,
    hidden: bool,
    make: impl FnOnce(&Context, Handle) -> A,
) -> Result<(), String> {
    let events = EventLoop::<Instant>::with_user_event().build().map_err(|e| e.to_string())?;
    let ctx = Context::default();
    let proxy = events.create_proxy();
    ctx.set_request_repaint_callback(move |r| {
        // The loop may already have ended.
        let _ = proxy.send_event(Instant::now() + r.delay.min(Duration::from_secs(3600)));
    });
    let mut host = Host {
        ctx,
        builder: builder.with_visible(!hidden),
        make: Some(make),
        open: None,
        due: None,
        last: Instant::now(),
        error: None,
    };
    events.run_app(&mut host).map_err(|e| e.to_string())?;
    host.error.map_or(Ok(()), Err)
}

impl<A: App> Open<A> {
    /// Runs the app once, draws the result and carries out what it asked of the window.
    /// Returns false if the window should close.
    fn frame(&mut self, ctx: &Context) -> bool {
        egui_winit::update_viewport_info(&mut self.info, ctx, &self.window, false);
        let mut input = self.input.take_egui_input(&self.window);
        input.viewports.insert(ViewportId::ROOT, self.info.clone());
        self.info.events.clear();
        let app = &mut self.app;
        let mut out = ctx.run_ui(input, |ui| app.ui(ui));
        self.input.handle_platform_output(&self.window, out.platform_output);

        self.painter.update_textures(&out.textures_delta);
        let size = self.window.inner_size();
        // An empty picture means the app is hidden and drew nothing.
        if size.width > 0 && size.height > 0 && !out.shapes.is_empty() {
            self.painter.resize(size.width as usize, size.height as usize);
            let rows = self.painter.draw(ctx, out.shapes, out.pixels_per_point, super::c(super::BG));
            self.show_rows(rows);
        }
        self.painter.free_textures(&out.textures_delta);
        out.textures_delta.clear();

        let commands = out.viewport_output.into_values().flat_map(|v| v.commands);
        egui_winit::process_viewport_commands(ctx, &mut self.info, commands, &self.window, &mut Vec::new());
        !self.info.close_requested()
    }

    fn show_rows(&self, rows: std::ops::Range<usize>) {
        let w = self.painter.width;
        self.handle.show_picture(w, rows.start, &self.painter.pixels[rows.start * w..rows.end * w]);
    }
}

impl<A: App, F: FnOnce(&Context, Handle) -> A> Host<A, F> {
    fn open(&mut self, events: &ActiveEventLoop) -> Result<(), String> {
        let hidden = self.builder.clone().with_visible(false);
        let window = egui_winit::create_window(&self.ctx, events, &hidden).map_err(|e| e.to_string())?;
        if let Some(m) = window.current_monitor().or_else(|| events.primary_monitor()) {
            let (area, size, at) = (m.size(), window.outer_size(), m.position());
            let middle = |all: u32, own: u32| (all.saturating_sub(own) / 2) as i32;
            let place = (at.x + middle(area.width, size.width), at.y + middle(area.height, size.height));
            window.set_outer_position(PhysicalPosition::new(place.0, place.1));
        }
        let handle = match window.window_handle().map(|h| h.as_raw()) {
            Ok(RawWindowHandle::Win32(h)) => Handle(h.hwnd.get()),
            _ => return Err("Windows gave the window no handle".into()),
        };
        let scale = Some(window.scale_factor() as f32);
        let input = egui_winit::State::new(self.ctx.clone(), ViewportId::ROOT, events, scale, None, Some(4096));
        let mut info = ViewportInfo::default();
        egui_winit::update_viewport_info(&mut info, &self.ctx, &window, true);
        let make = self.make.take().ok_or("the window was already opened")?;
        let app = make(&self.ctx, handle);
        let mut open = Open { window, handle, input, info, painter: Painter::default(), app };
        // Drawn before it is shown, so no empty window flashes up.
        open.frame(&self.ctx);
        if self.builder.visible != Some(false) {
            open.window.set_visible(true);
            open.window.focus_window();
        }
        self.open = Some(open);
        Ok(())
    }

    fn draw(&mut self, events: &ActiveEventLoop) {
        self.due = None;
        self.last = Instant::now();
        if let Some(o) = &mut self.open
            && !o.frame(&self.ctx)
        {
            events.exit();
        }
    }

    fn draw_at(&mut self, t: Instant) {
        let t = t.max(self.last + FRAME);
        self.due = Some(self.due.map_or(t, |d| d.min(t)));
    }
}

impl<A: App, F: FnOnce(&Context, Handle) -> A> ApplicationHandler<Instant> for Host<A, F> {
    fn resumed(&mut self, events: &ActiveEventLoop) {
        if self.open.is_none()
            && let Err(e) = self.open(events)
        {
            self.error = Some(e);
            events.exit();
        }
    }

    fn new_events(&mut self, _: &ActiveEventLoop, _: StartCause) {}

    fn user_event(&mut self, _: &ActiveEventLoop, at: Instant) {
        self.draw_at(at);
    }

    fn window_event(&mut self, events: &ActiveEventLoop, _: WindowId, event: WindowEvent) {
        let Some(o) = &mut self.open else { return };
        match event {
            // Part of the window became visible again; the last picture is still right.
            WindowEvent::RedrawRequested => o.show_rows(0..o.painter.height),
            WindowEvent::CloseRequested => {
                if o.app.may_close() {
                    events.exit();
                }
            }
            e => {
                let repaint = o.input.on_window_event(&o.window, &e).repaint;
                if matches!(e, WindowEvent::MouseInput { .. }) {
                    // At once, so the press counts where it happened and not where the mouse went next.
                    self.draw(events);
                } else if repaint {
                    self.draw_at(Instant::now());
                }
            }
        }
    }

    fn about_to_wait(&mut self, events: &ActiveEventLoop) {
        if self.due.is_some_and(|d| d <= Instant::now()) {
            self.draw(events);
        }
        events.set_control_flow(self.due.map_or(ControlFlow::Wait, ControlFlow::WaitUntil));
    }
}
