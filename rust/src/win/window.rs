//! One running copy at a time, and showing or hiding its window.
use super::wide;
use std::ptr;
use windows_sys::Win32::Foundation::{CloseHandle, ERROR_ALREADY_EXISTS, GetLastError, HANDLE, HWND, LocalFree};
use windows_sys::Win32::Graphics::Dwm::{
    DWMWA_USE_IMMERSIVE_DARK_MODE, DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND, DwmSetWindowAttribute,
};
use windows_sys::Win32::Security::Authorization::{
    ConvertStringSecurityDescriptorToSecurityDescriptorW, SDDL_REVISION_1,
};
use windows_sys::Win32::Security::SECURITY_ATTRIBUTES;
use windows_sys::Win32::System::Threading::{
    CreateEventW, CreateMutexW, EVENT_MODIFY_STATE, INFINITE, OpenEventW, SetEvent, WaitForSingleObject,
};
use windows_sys::Win32::UI::WindowsAndMessaging::{
    ASFW_ANY, AllowSetForegroundWindow, IsIconic, SW_HIDE, SW_RESTORE, SW_SHOW, SetForegroundWindow, ShowWindow,
};

const MUTEX: &str = r"Local\NetCombine_SingleInstance_v1";
const EVENT: &str = r"Local\NetCombine_WakeWindow_v1";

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
        Self::named(MUTEX, EVENT)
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

/// A window handle that can be kept anywhere. Zero means no window yet.
#[derive(Clone, Copy, Default, PartialEq, Eq)]
pub struct Window(pub isize);

impl Window {
    fn raw(self) -> HWND {
        self.0 as HWND
    }

    pub fn hide(self) {
        // SAFETY: an invalid window is reported, not dereferenced.
        unsafe { ShowWindow(self.raw(), SW_HIDE) };
    }

    pub fn show(self) {
        // SAFETY: as above.
        unsafe {
            let how = if IsIconic(self.raw()) != 0 { SW_RESTORE } else { SW_SHOW };
            ShowWindow(self.raw(), how);
            SetForegroundWindow(self.raw());
        }
    }

    /// Rounded corners and dark edges on Windows 11.
    pub fn style(self) {
        for (what, value) in
            [(DWMWA_USE_IMMERSIVE_DARK_MODE, 1i32), (DWMWA_WINDOW_CORNER_PREFERENCE, DWMWCP_ROUND)]
        {
            // SAFETY: both attributes take a pointer to a 32-bit value.
            unsafe { DwmSetWindowAttribute(self.raw(), what as u32, (&raw const value).cast(), 4) };
        }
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
}
