//! The icon next to the clock.
use super::wide;
use crate::logo;
use std::cell::RefCell;
use std::ptr;
use std::sync::atomic::{AtomicIsize, Ordering};
use std::sync::{Arc, Mutex, mpsc};
use windows_sys::Win32::Foundation::{HWND, LPARAM, LRESULT, POINT, WPARAM};
use windows_sys::Win32::System::LibraryLoader::GetModuleHandleW;
use windows_sys::Win32::UI::Shell::{
    NIF_ICON, NIF_INFO, NIF_MESSAGE, NIF_TIP, NIIF_INFO, NIIF_NOSOUND, NIM_ADD, NIM_DELETE, NIM_MODIFY,
    NOTIFYICONDATAW, Shell_NotifyIconW,
};
use windows_sys::Win32::UI::WindowsAndMessaging::{
    AppendMenuW, CreateIconFromResourceEx, CreatePopupMenu, CreateWindowExW, DefWindowProcW, DestroyMenu,
    DestroyWindow, DispatchMessageW, GetCursorPos, GetMessageW, HICON, MF_CHECKED, MF_GRAYED, MF_SEPARATOR, MF_STRING,
    MSG, PostMessageW, PostQuitMessage, RegisterClassExW, RegisterWindowMessageW, SetForegroundWindow,
    SetMenuDefaultItem, TPM_BOTTOMALIGN, TPM_NONOTIFY, TPM_RETURNCMD, TPM_RIGHTBUTTON, TrackPopupMenu, WM_APP,
    WM_CONTEXTMENU, WM_DESTROY, WM_ENDSESSION, WM_LBUTTONDBLCLK, WM_LBUTTONUP, WM_NULL, WM_RBUTTONUP, WNDCLASSEXW,
    WS_POPUP,
};

const ICON_EVENT: u32 = WM_APP + 101;
const QUIT: u32 = WM_APP + 102;
const REFRESH: u32 = WM_APP + 103;
const BALLOON: u32 = WM_APP + 104;

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Event {
    Open,
    Toggle,
    Autostart,
    Exit,
    /// Windows is shutting down; the program ends right after this returns.
    SessionEnd,
}

/// What the tooltip and menu show.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Info {
    pub tooltip: String,
    /// Label of the start/stop entry.
    pub toggle: String,
    pub can_toggle: bool,
    pub autostart: bool,
}

#[derive(Default)]
struct Shared {
    hwnd: AtomicIsize,
    info: Mutex<Info>,
    balloon: Mutex<(String, String)>,
}

pub struct Tray(Arc<Shared>);

struct Icon {
    shared: Arc<Shared>,
    events: Box<dyn Fn(Event)>,
    icon: HICON,
    /// Sent to every window when Explorer restarts and has forgotten all icons.
    taskbar_created: u32,
}

thread_local! {
    static ICON: RefCell<Option<Icon>> = const { RefCell::new(None) };
}

impl Tray {
    /// Shows the icon. `events` is called on the tray's own thread.
    pub fn new(info: Info, events: impl Fn(Event) + Send + 'static) -> Self {
        let shared = Arc::new(Shared { info: Mutex::new(info), ..Default::default() });
        let (ready, wait) = mpsc::channel();
        let s = shared.clone();
        std::thread::Builder::new()
            .name("tray".into())
            .spawn(move || run(s, Box::new(events), ready))
            .expect("the tray thread starts");
        let _ = wait.recv();
        Self(shared)
    }

    fn post(&self, message: u32) {
        let hwnd = self.0.hwnd.load(Ordering::Acquire);
        if hwnd != 0 {
            // SAFETY: posting to a window that is gone just fails.
            unsafe { PostMessageW(hwnd as HWND, message, 0, 0) };
        }
    }

    pub fn update(&self, info: Info) {
        let old = std::mem::replace(&mut *self.0.info.lock().unwrap(), info.clone());
        if old.tooltip != info.tooltip {
            self.post(REFRESH);
        }
    }

    pub fn balloon(&self, title: &str, body: &str) {
        *self.0.balloon.lock().unwrap() = (title.into(), body.into());
        self.post(BALLOON);
    }

    /// Removes the icon.
    pub fn close(&self) {
        self.post(QUIT);
    }
}

fn run(shared: Arc<Shared>, events: Box<dyn Fn(Event)>, ready: mpsc::Sender<()>) {
    let class = wide("NetCombineTrayWindow");
    // SAFETY: strings are NUL-terminated and outlive the calls; the window lives on this thread only.
    unsafe {
        let module = GetModuleHandleW(ptr::null());
        let wc = WNDCLASSEXW {
            cbSize: size_of::<WNDCLASSEXW>() as u32,
            lpfnWndProc: Some(window_proc),
            hInstance: module,
            lpszClassName: class.as_ptr(),
            ..Default::default()
        };
        RegisterClassExW(&wc);
        let image = logo::icon_image(32);
        let icon = CreateIconFromResourceEx(image.as_ptr(), image.len() as u32, 1, 0x0003_0000, 32, 32, 0);
        let taskbar_created = RegisterWindowMessageW(wide("TaskbarCreated").as_ptr());
        ICON.set(Some(Icon { shared: shared.clone(), events, icon, taskbar_created }));
        let none = ptr::null_mut();
        let hwnd = CreateWindowExW(0, class.as_ptr(), class.as_ptr(), WS_POPUP, 0, 0, 0, 0, none, none, module, ptr::null());
        shared.hwnd.store(hwnd as isize, Ordering::Release);
        with(|i| i.notify(hwnd, NIM_ADD, NIF_MESSAGE | NIF_ICON | NIF_TIP));
        let _ = ready.send(());
        let mut msg = MSG::default();
        while !hwnd.is_null() && GetMessageW(&mut msg, ptr::null_mut(), 0, 0) > 0 {
            DispatchMessageW(&msg);
        }
    }
}

fn with<R>(f: impl FnOnce(&Icon) -> R) -> Option<R> {
    // Windows may call the window again while a menu is open, so only shared borrows are taken.
    ICON.with_borrow(|i| i.as_ref().map(f))
}

fn copy(to: &mut [u16], text: &str) {
    let room = to.len() - 1;
    let mut n = 0;
    for ch in text.chars() {
        let mut b = [0; 2];
        let units = ch.encode_utf16(&mut b);
        if n + units.len() > room {
            break;
        }
        to[n..n + units.len()].copy_from_slice(units);
        n += units.len();
    }
    to[n] = 0;
}

impl Icon {
    fn notify(&self, hwnd: HWND, what: u32, flags: u32) {
        let mut n = NOTIFYICONDATAW {
            cbSize: size_of::<NOTIFYICONDATAW>() as u32,
            hWnd: hwnd,
            uID: 1,
            uFlags: flags,
            uCallbackMessage: ICON_EVENT,
            hIcon: self.icon,
            dwInfoFlags: NIIF_INFO | NIIF_NOSOUND,
            ..Default::default()
        };
        copy(&mut n.szTip, &self.shared.info.lock().unwrap().tooltip);
        if flags & NIF_INFO != 0 {
            let b = self.shared.balloon.lock().unwrap();
            copy(&mut n.szInfoTitle, &b.0);
            copy(&mut n.szInfo, &b.1);
        }
        // SAFETY: the structure is complete and `cbSize` matches it.
        unsafe { Shell_NotifyIconW(what, &n) };
    }

    fn menu(&self, hwnd: HWND) {
        let info = self.shared.info.lock().unwrap().clone();
        let entries = [
            (1, MF_STRING, "Open NetCombine", Event::Open),
            (0, MF_SEPARATOR, "", Event::Open),
            (2, if info.can_toggle { MF_STRING } else { MF_GRAYED }, info.toggle.as_str(), Event::Toggle),
            (0, MF_SEPARATOR, "", Event::Open),
            (3, if info.autostart { MF_CHECKED } else { MF_STRING }, "Start with Windows", Event::Autostart),
            (0, MF_SEPARATOR, "", Event::Open),
            (4, MF_STRING, "Exit NetCombine", Event::Exit),
        ];
        // SAFETY: the menu is destroyed after use and its texts outlive the calls that read them.
        let picked = unsafe {
            let menu = CreatePopupMenu();
            for (id, flags, text, _) in &entries {
                AppendMenuW(menu, *flags, *id, wide(text).as_ptr());
            }
            SetMenuDefaultItem(menu, 1, 0);
            let mut at = POINT::default();
            GetCursorPos(&mut at);
            // Without this the menu stays open when the user clicks elsewhere.
            SetForegroundWindow(hwnd);
            let how = TPM_RETURNCMD | TPM_NONOTIFY | TPM_RIGHTBUTTON | TPM_BOTTOMALIGN;
            let picked = TrackPopupMenu(menu, how, at.x, at.y, 0, hwnd, ptr::null());
            PostMessageW(hwnd, WM_NULL, 0, 0);
            DestroyMenu(menu);
            picked as usize
        };
        if let Some(e) = entries.iter().find(|e| e.0 != 0 && e.0 == picked) {
            (self.events)(e.3);
        }
    }
}

unsafe extern "system" fn window_proc(hwnd: HWND, msg: u32, w: WPARAM, l: LPARAM) -> LRESULT {
    match msg {
        ICON_EVENT => match (l & 0xFFFF) as u32 {
            WM_LBUTTONUP | WM_LBUTTONDBLCLK => _ = with(|i| (i.events)(Event::Open)),
            WM_RBUTTONUP | WM_CONTEXTMENU => _ = with(|i| i.menu(hwnd)),
            _ => {}
        },
        REFRESH => _ = with(|i| i.notify(hwnd, NIM_MODIFY, NIF_ICON | NIF_TIP)),
        BALLOON => _ = with(|i| i.notify(hwnd, NIM_MODIFY, NIF_INFO | NIF_ICON | NIF_TIP)),
        WM_ENDSESSION if w != 0 => _ = with(|i| (i.events)(Event::SessionEnd)),
        QUIT => {
            with(|i| i.notify(hwnd, NIM_DELETE, 0));
            // SAFETY: this is the thread that made the window.
            unsafe { DestroyWindow(hwnd) };
        }
        // SAFETY: ends this thread's message loop.
        WM_DESTROY => unsafe { PostQuitMessage(0) },
        _ if with(|i| i.taskbar_created == msg && msg != 0) == Some(true) => {
            with(|i| i.notify(hwnd, NIM_ADD, NIF_MESSAGE | NIF_ICON | NIF_TIP));
        }
        // SAFETY: passes on exactly what Windows sent.
        _ => return unsafe { DefWindowProcW(hwnd, msg, w, l) },
    }
    0
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn long_texts_are_cut_between_characters() {
        let mut b = [7u16; 4];
        copy(&mut b, "ab😀");
        assert_eq!(b, [97, 98, 0, 7]);
        copy(&mut b, "a😀");
        assert_eq!(String::from_utf16_lossy(&b[..3]), "a😀");
        assert_eq!(b[3], 0);
    }

    #[test]
    fn the_icon_comes_and_goes() {
        let t = Tray::new(Info { tooltip: "NetCombine test".into(), ..Default::default() }, |_| {});
        assert_ne!(t.0.hwnd.load(Ordering::Acquire), 0);
        t.update(Info { tooltip: "NetCombine test 2".into(), ..Default::default() });
        t.close();
    }
}
