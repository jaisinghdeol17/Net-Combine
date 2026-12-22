//! The Setup and Uninstall window.
use super::*;
use crate::installer::{self, Options};
use std::path::PathBuf;
use std::sync::Mutex;

#[derive(Clone, Debug, PartialEq)]
pub enum Step {
    Ready,
    Working(f64, String),
    Done,
    Failed(String),
}

#[derive(Clone, Copy)]
pub struct Choices {
    pub desktop: bool,
    pub start_menu: bool,
    pub launch: bool,
}

/// What is shown.
pub struct Page<'a> {
    pub uninstall: bool,
    pub dir: &'a str,
    pub step: &'a Step,
    pub logo: &'a TextureHandle,
}

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Pressed {
    Go,
    Close,
    Minimize,
}

const RIGHT: f32 = 516.0;

pub fn draw(ui: &mut Ui, page: &Page, choices: &mut Choices, motion: &mut Motion) -> Option<Pressed> {
    motion.begin(ui.ctx());
    let mut cv = Canvas::new(ui, motion);
    cv.p.rect_filled(cv.ui.max_rect(), 0, c(BG));
    let un = page.uninstall;
    let mut pressed = cv.title_bar(page.logo, 18.0).map(|b| match b {
        TitleButton::Minimize => Pressed::Minimize,
        TitleButton::Close => Pressed::Close,
    });
    let name = if un { "Uninstall NetCombine" } else { "NetCombine Setup" };
    cv.text(41.0, 19.0, At::Left, name, Font(12.5, Weight::SemiBold, TEXT));

    let about = concat!("Multi-WAN Internet Combiner  •  v", env!("CARGO_PKG_VERSION"));
    let (head, sub) = match (page.step, un) {
        (Step::Done, false) => ("NetCombine Installed", "Ready to combine your internet connections."),
        (Step::Done, true) => ("NetCombine Uninstalled", "All components have been removed cleanly."),
        (Step::Working(..), false) => ("Installing NetCombine...", about),
        (Step::Working(..), true) => ("Removing NetCombine...", "Remove application files, shortcuts, and routes"),
        (_, false) => ("Install NetCombine", about),
        (_, true) => ("Uninstall NetCombine", "Remove application files, shortcuts, and routes"),
    };
    let mark = pos2(47.0, 84.0);
    if *page.step == Step::Done {
        cv.p.circle_filled(mark, 23.0, c(mix(BG, GREEN, 0.1)));
        cv.ring(mark, 21.5, 1.8, GREEN);
        cv.lines(&[vec2(-10.0, 1.0), vec2(-2.8, 8.3), vec2(11.0, -7.4)], mark, 2.8, GREEN);
    } else {
        cv.image(page.logo, Rect::from_center_size(mark, Vec2::splat(46.0)));
    }
    cv.text(84.0, 75.0, At::Left, head, Font(19.0, Weight::Bold, TEXT));
    cv.text(84.0, 97.0, At::Left, sub, Font(12.0, Weight::Regular, MUTED));

    let line = over(WHITE, LINE, SURFACE);
    let panel = |top: f32, h: f32| Rect::from_min_max(pos2(24.0, top), pos2(RIGHT, top + h));
    const TOP: f32 = 125.0;
    match page.step {
        Step::Ready => {
            cv.card(panel(TOP, 58.0), 11, SURFACE, Some(line));
            cv.text(38.0, TOP + 19.0, At::Left, "DESTINATION FOLDER", Font(10.0, Weight::Bold, MUTED));
            cv.text_in(38.0, TOP + 38.0, At::Left, page.dir, Font(12.5, Weight::Medium, TEXT), 464.0);
            let top = TOP + 72.0;
            if un {
                let text = "This will stop any active NetCombine process, restore Windows routing, and remove \
                            installed files and shortcuts.";
                cv.card(panel(top, 60.0), 11, SURFACE, Some(line));
                cv.paragraph(38.0, top + 14.0, text, Font(12.0, Weight::Regular, MUTED), 464.0, 3);
            } else {
                cv.card(panel(top, 98.0), 11, SURFACE, Some(line));
                for (i, (on, label)) in [
                    (&mut choices.desktop, "Create Desktop shortcut"),
                    (&mut choices.start_menu, "Add Start Menu shortcut & uninstaller"),
                    (&mut choices.launch, "Launch NetCombine after installation"),
                ]
                .into_iter()
                .enumerate()
                {
                    check_box(&mut cv, pos2(38.0, top + 21.0 + 28.0 * i as f32), label, on);
                }
            }
        }
        Step::Working(part, text) => {
            cv.card(panel(TOP, 70.0), 11, SURFACE, Some(line));
            cv.text_in(42.0, TOP + 26.0, At::Left, text, Font(12.5, Weight::Medium, TEXT), 400.0);
            let pct = format!("{:.0}%", part * 100.0);
            cv.text(RIGHT - 18.0, TOP + 26.0, At::Right, &pct, Font(12.0, Weight::Bold, CYAN));
            let r = Rect::from_min_max(pos2(42.0, TOP + 45.0), pos2(RIGHT - 18.0, TOP + 53.0));
            cv.progress(r, *part, INNER, CYAN);
        }
        Step::Done => {
            let text = if un {
                "NetCombine has been cleanly uninstalled from this PC.".into()
            } else {
                format!("NetCombine has been installed to {} and registered in Windows Apps & Features.", page.dir)
            };
            let g = cv.galley(&text, Font(12.5, Weight::Regular, TEXT), 456.0, 3);
            cv.card(panel(TOP, g.size().y + 36.0), 11, SURFACE, Some(over(GREEN, 0.36, BG)));
            cv.p.galley(pos2(42.0, TOP + 18.0), g, Color32::WHITE);
        }
        Step::Failed(why) => {
            let red = [239, 68, 68];
            let g = cv.galley(&format!("Setup failed: {why}"), Font(12.5, Weight::Regular, RED_TEXT), 460.0, 8);
            cv.card(panel(TOP, g.size().y + 32.0), 11, mix(INNER, red, 0.1), Some(over(red, 0.45, BG)));
            cv.p.galley(pos2(40.0, TOP + 16.0), g, Color32::WHITE);
        }
    }

    let (label, fill) = match (page.step, un) {
        (Step::Ready, false) => ("Install", PRIMARY),
        (Step::Ready, true) => ("Uninstall", RED),
        (Step::Working(..), false) => ("Installing...", PRIMARY),
        (Step::Working(..), true) => ("Removing...", PRIMARY),
        (Step::Done, false) => ("Finish", PRIMARY),
        (Step::Done, true) => ("Close", PRIMARY),
        (Step::Failed(_), _) => ("Close", RED),
    };
    let top = 388.0 - Canvas::BUTTON_H;
    if cv.button(RIGHT, top, label, fill, !matches!(page.step, Step::Working(..))) {
        pressed = Some(Pressed::Go);
    }
    if *page.step == Step::Ready {
        let right = RIGHT - cv.button_width(label) - 10.0;
        if cv.button(right, top, "Cancel", SURFACE2, true) {
            pressed = Some(Pressed::Close);
        }
    }
    if motion.moving {
        ui.request_repaint();
    }
    pressed
}

fn check_box(cv: &mut Canvas, at: Pos2, label: &str, on: &mut bool) {
    let w = cv.width(label, 12.5, Weight::Medium) + 30.0;
    let row = Rect::from_min_size(pos2(at.x, at.y - 12.0), vec2(w, 24.0));
    if cv.click(row, label).clicked() {
        *on = !*on;
    }
    let b = Rect::from_center_size(pos2(at.x + 9.0, at.y), Vec2::splat(18.0));
    let (fill, line) = if *on { (PRIMARY, PRIMARY) } else { (INNER, over(CYAN, 0.36, INNER)) };
    cv.card(b, 5, fill, Some(line));
    if *on {
        cv.lines(&[vec2(-4.7, 0.4), vec2(-1.1, 4.0), vec2(5.0, -3.6)], b.center(), 2.0, WHITE);
    }
    cv.text(at.x + 28.0, at.y, At::Left, label, Font(12.5, Weight::Medium, TEXT));
}

struct Setup {
    uninstall: bool,
    dir: PathBuf,
    payload: &'static [u8],
    choices: Choices,
    step: Arc<Mutex<Step>>,
    logo: TextureHandle,
    motion: Motion,
}

/// Shows Setup, or the uninstaller.
pub fn run(payload: &'static [u8], dir: PathBuf, uninstall: bool) -> eframe::Result {
    let title = if uninstall { "Uninstall NetCombine" } else { "NetCombine Setup" };
    eframe::run_native(
        title,
        super::window(title, [540.0, 408.0]),
        Box::new(move |cc| {
            prepare(&cc.egui_ctx);
            window_handle(cc).style();
            Ok(Box::new(Setup {
                uninstall,
                dir,
                payload,
                choices: Choices { desktop: true, start_menu: true, launch: true },
                step: Arc::new(Mutex::new(Step::Ready)),
                logo: logo(&cc.egui_ctx),
                motion: Motion::default(),
            }))
        }),
    )
}

impl eframe::App for Setup {
    fn logic(&mut self, ctx: &Context, _: &mut eframe::Frame) {
        // Closing halfway would leave a broken installation.
        let busy = matches!(*self.step.lock().unwrap(), Step::Working(..));
        if busy && ctx.input(|i| i.viewport().close_requested()) {
            ctx.send_viewport_cmd(eframe::egui::ViewportCommand::CancelClose);
        }
    }

    fn ui(&mut self, ui: &mut Ui, _: &mut eframe::Frame) {
        use eframe::egui::ViewportCommand;
        let step = self.step.lock().unwrap().clone();
        let dir = self.dir.display().to_string();
        let page = Page { uninstall: self.uninstall, dir: &dir, step: &step, logo: &self.logo };
        match draw(ui, &page, &mut self.choices, &mut self.motion) {
            Some(Pressed::Minimize) => ui.send_viewport_cmd(ViewportCommand::Minimized(true)),
            Some(Pressed::Close) => ui.send_viewport_cmd(ViewportCommand::Close),
            Some(Pressed::Go) if step == Step::Ready => self.work(ui.ctx().clone()),
            Some(Pressed::Go) => {
                if step == Step::Done && !self.uninstall && self.choices.launch {
                    let _ = installer::launch(&self.dir);
                }
                ui.send_viewport_cmd(ViewportCommand::Close);
            }
            None => {}
        }
    }
}

impl Setup {
    fn work(&self, ctx: Context) {
        *self.step.lock().unwrap() = Step::Working(0.0, String::new());
        ctx.request_repaint();
        let (step, dir, payload, uninstall) = (self.step.clone(), self.dir.clone(), self.payload, self.uninstall);
        let o = Options { desktop: self.choices.desktop, start_menu: self.choices.start_menu, update: false };
        std::thread::spawn(move || {
            let report = |part: f64, text: &str| {
                *step.lock().unwrap() = Step::Working(part, text.into());
                ctx.request_repaint();
            };
            let result = if uninstall {
                installer::uninstall(&dir, &report)
            } else {
                installer::install(payload, &dir, o, &report)
            };
            *step.lock().unwrap() = result.map_or_else(Step::Failed, |()| Step::Done);
            ctx.request_repaint();
        });
    }
}
