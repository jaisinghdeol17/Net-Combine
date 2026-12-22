//! One running copy at a time, and showing or hiding its window.
use super::wide;
use std::ptr;
use std::time::{Duration, Instant};
use windows_sys::Win32::Foundation::{CloseHandle, ERROR_ALREADY_EXISTS, GetLastError, HANDLE, HWND, LocalFree, WAIT_OBJECT_0};
use windows_sys::Win32::Graphics::Dwm::{
    DWMWA_USE_IMMERSIVE_DARK_MODE, DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND, DwmSetWindowAttribute,
};
use windows_sys::Win32::Graphics::Gdi::{
    BI_RGB, BITMAPINFO, BITMAPINFOHEADER, DIB_RGB_COLORS, GetDC, ReleaseDC, SetDIBitsToDevice,
};
use windows_sys::Win32::Security::Authorization::{
    ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1,
};
use windows_sys::Win32::Security::SECURITY_ATTRIBUTES;
use windows_sys::Win32::System::Threading::{
    CreateEventW, CreateMutexW, EVENT_MODIFY_STATE, INFINITE, OpenEventW, SYNCHRONIZATION_SYNCHRONIZE, SetEvent, WaitForSingleObject,
};
use windows_sys::Win32::UI::WindowsAndMessaging::{ASFW_ANY, AllowSetForegroundWindow};

const MUTEX: &str = r"Local\NetCombine_SingleInstance_v1";
const EVENT: &str = r"Local\NetCombine_WakeWindow_v1";
/// How long a copy may take to end.
const ENDING: Duration = Duration::from_secs(4);

/// Marks this copy as the running one until released.
pub struct Instance {
    mutex: HANDLE,
    wake: HANDLE,
}

// SAFETY: Windows handles may be used from any thread.
unsafe impl Send for Instance {}
unsafe impl Sync for Instance {}

impl Instance {
    /// Returns `None` if NetCombine already runs, after asking that copy to show its window.
    pub fn acquire() -> Option<Self> {
        Self::wait_or_take(MUTEX, EVENT)
    }

    /// A copy that is just ending still holds the name for a moment, but no longer answers. Then
    /// this one waits for it to be gone instead of ending too.
    fn wait_or_take(mutex: &str, event: &str) -> Option<Self> {
        let limit = Instant::now() + ENDING;
        loop {
            let me = Self::named(mutex, event);
            if me.is_some() || !unanswered(event) || Instant::now() > limit {
                return me;
            }
        }
    }

    fn named(mutex: &str, event: &str) -> Option<Self> {
        let (m, e, sddl) = (wide(mutex), wide(event), wide("D:(A;;GA;;;AU)"));
        // SAFETY: strings are NUL-terminated; the descriptor is freed after its last use.
        unsafe {
            // Lets a copy without administrator rights wake one that has them.
            let mut sd = ptr::null_mut();
            ConvertStringSecurityDescriptorToSecurityDescriptorW(
                sddl.as_ptr(),
                SDDL_REVISION_1,
                &mut sd,
                ptr::null_mut(),
            );
            let sa = SECURITY_ATTRIBUTES {
                nLength: size_of::<SECURITY_ATTRIBUTES>() as u32,
                lpSecurityDescriptor: sd,
                bInheritHandle: 0,
            };
            let mutex = CreateMutexW(&sa, 0, m.as_ptr());
            let taken = GetLastError() == ERROR_ALREADY_EXISTS;
            let me = if taken || mutex.is_null() {
                AllowSetForegroundWindow(ASFW_ANY);
                let other = OpenEventW(EVENT_MODIFY_STATE, 0, e.as_ptr());
                if !other.is_null() {
                    SetEvent(other);
                    CloseHandle(other);
                }
                if !mutex.is_null() {
                    CloseHandle(mutex);
                }
                None
            } else {
                Some(Self { mutex, wake: CreateEventW(&sa, 0, 0, e.as_ptr()) })
            };
            LocalFree(sd);
            me
        }
    }

    /// Waits until another copy was started. Returns false if waiting isn't possible.
    pub fn wait_for_wake(&self) -> bool {
        // SAFETY: the event stays open; `release` leaves it to the process end.
        unsafe { WaitForSingleObject(self.wake, INFINITE) == 0 }
    }

    /// Lets another copy become the running one. Call once.
    pub fn release(&self) {
        // SAFETY: closing the only handle removes the mutex.
        unsafe { CloseHandle(self.mutex) };
    }
}

/// Whether a copy asked to show its window did not react.
fn unanswered(event: &str) -> bool {
    std::thread::sleep(Duration::from_millis(100));
    let e = wide(event);
    // SAFETY: the name is NUL-terminated and the handle is closed after its only use.
    unsafe {
        let other = OpenEventW(SYNCHRONIZATION_SYNCHRONIZE, 0, e.as_ptr());
        // No event any more: that copy has just gone.
        let open = other.is_null() || WaitForSingleObject(other, 0) == WAIT_OBJECT_0;
        if !other.is_null() {
            CloseHandle(other);
        }
        open
    }
}

/// A window handle that can be kept anywhere. Zero means no window yet.
#[derive(Clone, Copy, Default, PartialEq, Eq)]
pub struct Window(pub isize);

impl Window {
    /// Rounded corners and dark edges on Windows 11.
    pub fn style(self) {
        self.set(DWMWA_USE_IMMERSIVE_DARK_MODE, 1);
        self.set(DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND);
    }

    /// Puts a picture (`0x00RRGGBB`, from the top row down) into the window, `top` rows down.
    pub fn show_picture(self, width: usize, top: usize, pixels: &[u32]) {
        if pixels.is_empty() || !pixels.len().is_multiple_of(width) {
            return;
        }
        let (w, h) = (width as i32, (pixels.len() / width) as i32);
        let about = BITMAPINFO {
            bmiHeader: BITMAPINFOHEADER {
                biSize: size_of::<BITMAPINFOHEADER>() as u32,
                biWidth: w,
                biHeight: -h, // the first row is the top one
                biPlanes: 1,
                biBitCount: 32,
                biCompression: BI_RGB,
                ..Default::default()
            },
            ..Default::default()
        };
        let hwnd = self.0 as HWND;
        // SAFETY: `pixels` holds exactly the rows described; a window that is gone gives no DC.
        unsafe {
            let dc = GetDC(hwnd);
            if !dc.is_null() {
                let (data, rows) = (pixels.as_ptr().cast(), h as u32);
                SetDIBitsToDevice(dc, 0, top as i32, width as u32, rows, 0, 0, 0, rows, data, &about, DIB_RGB_COLORS);
                ReleaseDC(hwnd, dc);
            }
        }
    }

    fn set(self, what: i32, value: i32) {
        // SAFETY: these attributes take a pointer to a 32-bit value; a window that is gone is reported.
        unsafe { DwmSetWindowAttribute(self.0 as HWND, what as u32, (&raw const value).cast(), 4) };
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_second_copy_wakes_the_first() {
        let id = std::process::id();
        let (m, e) = (format!(r"Local\NetCombine_Test_M{id}"), format!(r"Local\NetCombine_Test_E{id}"));
        let first = Instance::named(&m, &e).unwrap();
        assert!(Instance::named(&m, &e).is_none());
        assert!(first.wait_for_wake());
        first.release();
        assert!(Instance::named(&m, &e).is_some());
    }

    #[test]
    fn starting_while_the_previous_copy_ends_still_opens() {
        let id = std::process::id();
        let (m, e) = (format!(r"Local\NetCombine_Test_M2{id}"), format!(r"Local\NetCombine_Test_E2{id}"));
        let ending = Instance::named(&m, &e).unwrap();
        // It no longer waits to be woken, and lets go a little later.
        let t = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(400));
            ending.release();
        });
        assert!(Instance::wait_or_take(&m, &e).is_some());
        t.join().unwrap();
    }

    #[test]
    fn a_copy_that_answers_stays_the_only_one() {
        let id = std::process::id();
        let (m, e) = (format!(r"Local\NetCombine_Test_M3{id}"), format!(r"Local\NetCombine_Test_E3{id}"));
        let first = std::sync::Arc::new(Instance::named(&m, &e).unwrap());
        let f = first.clone();
        std::thread::spawn(move || while f.wait_for_wake() {});
        let t = Instant::now();
        assert!(Instance::wait_or_take(&m, &e).is_none());
        assert!(t.elapsed() < Duration::from_secs(1));
    }
}
