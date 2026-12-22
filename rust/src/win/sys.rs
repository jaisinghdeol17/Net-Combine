//! Small questions and requests to Windows.
use super::wide;
use std::io;
use std::os::windows::process::CommandExt;
use std::path::PathBuf;
use std::process::{Command, Output};
use windows_sys::Win32::Foundation::{CloseHandle, LocalFree, SYSTEMTIME};
use windows_sys::Win32::Security::Authorization::ConvertSidToStringSidW;
use windows_sys::Win32::Security::{GetTokenInformation, TOKEN_ELEVATION, TOKEN_QUERY, TOKEN_USER, TokenElevation, TokenUser};
use windows_sys::Win32::System::LibraryLoader::{GetProcAddress, LOAD_LIBRARY_SEARCH_SYSTEM32, LoadLibraryExW};
use windows_sys::Win32::System::SystemInformation::{GetLocalTime, GetSystemDirectoryW};
use windows_sys::Win32::System::SystemInformation::{
    IMAGE_FILE_MACHINE, IMAGE_FILE_MACHINE_AMD64, IMAGE_FILE_MACHINE_ARM64, IMAGE_FILE_MACHINE_I386,
};
use windows_sys::Win32::System::Threading::{
    CREATE_NO_WINDOW, GetCurrentProcess, HIGH_PRIORITY_CLASS, IsWow64Process2, NORMAL_PRIORITY_CLASS,
    OpenProcessToken, SetPriorityClass,
};

use windows_sys::Win32::UI::Shell::ShellExecuteW;
use windows_sys::Win32::UI::WindowsAndMessaging::SW_SHOWNORMAL;

pub const RELEASES_URL: &str = "https://github.com/jaisinghdeol17/Net-Combine/releases/latest";

/// Whether this program runs as administrator.
pub fn is_elevated() -> bool {
    // SAFETY: the token is closed, and the structure and its size match the request.
    unsafe {
        let mut token = std::ptr::null_mut();
        if OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) == 0 {
            return false;
        }
        let mut e = TOKEN_ELEVATION::default();
        let mut len = 0;
        let size = size_of::<TOKEN_ELEVATION>() as u32;
        let ok = GetTokenInformation(token, TokenElevation, (&raw mut e).cast(), size, &mut len);
        CloseHandle(token);
        ok != 0 && e.TokenIsElevated != 0
    }
}

/// Explains why this build can't run its network driver here, if it can't. Windows on ARM can
/// run the x64 app, but not its driver.
pub fn check_supported_pc() -> Result<(), String> {
    let (mut process, mut native) = (0, 0);
    // SAFETY: both outputs are writable.
    if unsafe { IsWow64Process2(GetCurrentProcess(), &mut process, &mut native) } == 0 {
        return Ok(()); // can't tell, so don't stand in the way
    }
    check_machine(cfg!(target_arch = "aarch64"), native)
}

fn check_machine(arm_build: bool, native: IMAGE_FILE_MACHINE) -> Result<(), String> {
    match (arm_build, native) {
        (false, IMAGE_FILE_MACHINE_AMD64) | (true, IMAGE_FILE_MACHINE_ARM64) => Ok(()),
        (false, IMAGE_FILE_MACHINE_ARM64) => Err(format!(
            "this PC has an ARM64 processor, so it needs the ARM64 version of NetCombine (NetCombine-Setup-arm64.exe) from {RELEASES_URL}"
        )),
        (_, IMAGE_FILE_MACHINE_I386) => {
            Err("this PC runs 32-bit Windows; NetCombine needs 64-bit Windows 10 or 11".into())
        }
        _ => Err(format!(
            "this version of NetCombine doesn't match this PC's processor; download the matching one from {RELEASES_URL}"
        )),
    }
}

/// Keeps traffic moving while other programs are busy.
pub fn set_high_priority(on: bool) {
    // SAFETY: changes only this process.
    unsafe { SetPriorityClass(GetCurrentProcess(), if on { HIGH_PRIORITY_CLASS } else { NORMAL_PRIORITY_CLASS }) };
}

/// Makes Windows forget looked-up names, so it asks again through the new route.
pub fn flush_dns() {
    let name = wide("dnsapi.dll");
    // SAFETY: the function takes no arguments and returns a BOOL.
    unsafe {
        let m = LoadLibraryExW(name.as_ptr(), std::ptr::null_mut(), LOAD_LIBRARY_SEARCH_SYSTEM32);
        if m.is_null() {
            return;
        }
        if let Some(f) = GetProcAddress(m, c"DnsFlushResolverCache".as_ptr().cast()) {
            let f: unsafe extern "system" fn() -> i32 = std::mem::transmute(f);
            f();
        }
    }
}

/// Date and time in the PC's own time zone.
pub fn local_time() -> SYSTEMTIME {
    let mut t = SYSTEMTIME::default();
    // SAFETY: the output is writable.
    unsafe { GetLocalTime(&mut t) };
    t
}

/// Full path of a Windows tool, so a look-alike elsewhere on the PC is never run.
pub fn system_tool(name: &str) -> PathBuf {
    let mut buf = [0u16; 260];
    // SAFETY: the length matches the buffer.
    let n = unsafe { GetSystemDirectoryW(buf.as_mut_ptr(), buf.len() as u32) } as usize;
    let dir = if n == 0 || n > buf.len() { r"C:\Windows\System32".into() } else { String::from_utf16_lossy(&buf[..n]) };
    PathBuf::from(dir).join(name)
}

/// Runs a Windows tool without showing a console window.
pub fn run_hidden(tool: &str, args: &[&str]) -> io::Result<Output> {
    Command::new(system_tool(tool)).args(args).creation_flags(CREATE_NO_WINDOW).output()
}

/// The signed-in user's security identifier, such as `S-1-5-21-...`.
pub fn current_user_sid() -> io::Result<String> {
    // SAFETY: the token is closed, the string freed, and the buffer aligned for TOKEN_USER.
    unsafe {
        let mut token = std::ptr::null_mut();
        if OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) == 0 {
            return Err(io::Error::last_os_error());
        }
        let mut buf = [0u64; 32];
        let mut len = 0;
        let size = size_of_val(&buf) as u32;
        let ok = GetTokenInformation(token, TokenUser, buf.as_mut_ptr().cast(), size, &mut len);
        CloseHandle(token);
        let user = &*buf.as_ptr().cast::<TOKEN_USER>();
        let mut text = std::ptr::null_mut();
        if ok == 0 || ConvertSidToStringSidW(user.User.Sid, &mut text) == 0 {
            return Err(io::Error::last_os_error());
        }
        let n = (0..).take_while(|i| *text.add(*i) != 0).count();
        let s = String::from_utf16_lossy(std::slice::from_raw_parts(text, n));
        LocalFree(text.cast());
        Ok(s)
    }
}

/// Starts this program again as administrator. Windows asks the user first.
pub fn relaunch_elevated() -> io::Result<()> {
    let exe = wide(&std::env::current_exe()?.to_string_lossy());
    let args = wide(&std::env::args().skip(1).collect::<Vec<_>>().join(" "));
    let verb = wide("runas");
    let none = std::ptr::null_mut();
    // SAFETY: all strings are NUL-terminated and outlive the call.
    let r = unsafe { ShellExecuteW(none, verb.as_ptr(), exe.as_ptr(), args.as_ptr(), std::ptr::null(), SW_SHOWNORMAL) };
    // Values above 32 mean success.
    if r as usize > 32 { Ok(()) } else { Err(io::Error::last_os_error()) }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn this_pc_is_supported_and_others_are_explained() {
        check_supported_pc().unwrap();
        assert!(check_machine(false, IMAGE_FILE_MACHINE_ARM64).unwrap_err().contains("NetCombine-Setup-arm64.exe"));
        assert!(check_machine(false, IMAGE_FILE_MACHINE_I386).unwrap_err().contains("32-bit"));
        assert!(check_machine(true, IMAGE_FILE_MACHINE_AMD64).unwrap_err().contains("match"));
    }

    #[test]
    fn tools_and_clock_work() {
        assert!(system_tool("netsh.exe").exists());
        assert!(local_time().wYear >= 2026);
        assert!(run_hidden("where.exe", &["cmd"]).unwrap().status.success());
    }
}
