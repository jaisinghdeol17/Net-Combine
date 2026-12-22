//! The virtual network adapter (WireGuard's signed Wintun driver).
use super::{TUNNEL_NAME, wide};
use crate::config::data_dir;
use sha2::{Digest, Sha256};
use std::ffi::c_void;
use std::io::{Error, ErrorKind, Result};
use std::path::{Path, PathBuf};
use std::sync::{Arc, OnceLock};
use std::{fs, ptr};
use windows_sys::Win32::Foundation::{
    CloseHandle, ERROR_NO_MORE_ITEMS, GetLastError, HANDLE, WAIT_OBJECT_0,
};
use windows_sys::Win32::System::LibraryLoader::{GetProcAddress, LOAD_WITH_ALTERED_SEARCH_PATH, LoadLibraryExW};
use windows_sys::Win32::System::Threading::{CreateEventW, INFINITE, SetEvent, WaitForMultipleObjects};
use windows_sys::core::GUID;

#[cfg(target_arch = "x86_64")]
const DLL: &[u8] = include_bytes!("../../wintun/amd64/wintun.dll");
#[cfg(target_arch = "x86_64")]
const DLL_SHA256: &str = "e5da8447dc2c320edc0fc52fa01885c103de8c118481f683643cacc3220dafce";
#[cfg(target_arch = "aarch64")]
const DLL: &[u8] = include_bytes!("../../wintun/arm64/wintun.dll");
#[cfg(target_arch = "aarch64")]
const DLL_SHA256: &str = "f7ba89005544be9d85231a9e0d5f23b2d15b3311667e2dad0debd344918a3f80";

const RING_BYTES: u32 = 0x80_0000;

/// Fixed identity, so Windows reuses one adapter and network instead of making new ones.
pub const ADAPTER_ID: u128 = 0x7A9C3E10_5E4B_4C89_912F_4E4554434D42;
const ADAPTER_GUID: GUID = GUID::from_u128(ADAPTER_ID);

type Raw = *mut c_void;

struct Api {
    create: unsafe extern "system" fn(*const u16, *const u16, *const GUID) -> Raw,
    close: unsafe extern "system" fn(Raw),
    luid: unsafe extern "system" fn(Raw, *mut u64),
    start: unsafe extern "system" fn(Raw, u32) -> Raw,
    end: unsafe extern "system" fn(Raw),
    wait_event: unsafe extern "system" fn(Raw) -> HANDLE,
    receive: unsafe extern "system" fn(Raw, *mut u32) -> *mut u8,
    release: unsafe extern "system" fn(Raw, *const u8),
    allocate: unsafe extern "system" fn(Raw, u32) -> *mut u8,
    send: unsafe extern "system" fn(Raw, *const u8),
}

fn hash(data: &[u8]) -> String {
    Sha256::digest(data).iter().map(|b| format!("{b:02x}")).collect()
}

/// Writes the driver library into `dir` unless a correct copy is already there.
pub fn install_to(dir: &Path) -> Result<PathBuf> {
    let path = dir.join("wintun.dll");
    let good = |p: &Path| fs::read(p).is_ok_and(|d| hash(&d) == DLL_SHA256);
    if !good(&path) {
        fs::create_dir_all(dir)?;
        fs::write(&path, DLL)?;
        if !good(&path) {
            return Err(Error::new(ErrorKind::InvalidData, "wintun.dll didn't match its checksum after writing"));
        }
    }
    Ok(path)
}

fn api() -> Result<&'static Api> {
    static API: OnceLock<std::result::Result<Api, String>> = OnceLock::new();
    API.get_or_init(|| load().map_err(|e| e.to_string())).as_ref().map_err(|e| Error::other(e.clone()))
}

#[allow(clippy::missing_transmute_annotations)] // the types are the fields of `Api`
fn load() -> Result<Api> {
    let beside_exe = std::env::current_exe().ok().and_then(|p| p.parent().map(Path::to_path_buf));
    let dll = beside_exe
        .into_iter()
        .chain([data_dir()])
        .find_map(|d| install_to(&d).ok())
        .ok_or_else(|| Error::other("couldn't write wintun.dll to any folder"))?;
    let path = wide(&dll.to_string_lossy());
    // SAFETY: loads a library whose contents were just verified; the signatures below are the
    // ones documented in wintun.h 0.14.
    unsafe {
        let module = LoadLibraryExW(path.as_ptr(), ptr::null_mut(), LOAD_WITH_ALTERED_SEARCH_PATH);
        if module.is_null() {
            return Err(Error::last_os_error());
        }
        macro_rules! get {
            ($name:literal) => {
                std::mem::transmute(
                    GetProcAddress(module, concat!($name, "\0").as_ptr())
                        .ok_or_else(|| Error::other(concat!("wintun.dll has no ", $name)))?,
                )
            };
        }
        Ok(Api {
            create: get!("WintunCreateAdapter"),
            close: get!("WintunCloseAdapter"),
            luid: get!("WintunGetAdapterLUID"),
            start: get!("WintunStartSession"),
            end: get!("WintunEndSession"),
            wait_event: get!("WintunGetReadWaitEvent"),
            receive: get!("WintunReceivePacket"),
            release: get!("WintunReleaseReceivePacket"),
            allocate: get!("WintunAllocateSendPacket"),
            send: get!("WintunSendPacket"),
        })
    }
}

/// Checks that the driver library can be loaded.
pub fn ready() -> Result<()> {
    api().map(|_| ())
}

/// NetCombine's virtual adapter. It is removed from Windows when dropped.
pub struct Adapter {
    api: &'static Api,
    raw: Raw,
    pub luid: u64,
}

// SAFETY: Wintun's functions may be called from any thread.
unsafe impl Send for Adapter {}
unsafe impl Sync for Adapter {}

impl Adapter {
    /// Creates the adapter. Needs administrator rights.
    pub fn create() -> Result<Arc<Self>> {
        let api = api()?;
        let name = wide(TUNNEL_NAME);
        // SAFETY: both strings are NUL-terminated and live across the call.
        unsafe {
            let raw = (api.create)(name.as_ptr(), name.as_ptr(), &ADAPTER_GUID);
            if raw.is_null() {
                return Err(Error::last_os_error());
            }
            let mut luid = 0;
            (api.luid)(raw, &mut luid);
            Ok(Arc::new(Self { api, raw, luid }))
        }
    }

    /// Connects the adapter and starts passing packets until the session is dropped.
    pub fn start(self: &Arc<Self>) -> Result<Session> {
        // SAFETY: `raw` is a live adapter; the session keeps it alive through the Arc.
        unsafe {
            let stop = CreateEventW(ptr::null(), 1, 0, ptr::null());
            if stop.is_null() {
                return Err(Error::last_os_error());
            }
            let raw = (self.api.start)(self.raw, RING_BYTES);
            if raw.is_null() {
                let e = Error::last_os_error();
                CloseHandle(stop);
                return Err(e);
            }
            Ok(Session { readable: (self.api.wait_event)(raw), adapter: self.clone(), raw, stop })
        }
    }
}

impl Drop for Adapter {
    fn drop(&mut self) {
        // SAFETY: sessions hold an Arc to the adapter, so none is left.
        unsafe { (self.api.close)(self.raw) }
    }
}

/// A running packet session.
pub struct Session {
    adapter: Arc<Adapter>,
    raw: Raw,
    readable: HANDLE,
    stop: HANDLE,
}

// SAFETY: Wintun's packet functions are documented as thread-safe.
unsafe impl Send for Session {}
unsafe impl Sync for Session {}

impl Session {
    /// Takes one packet from Windows if one is waiting.
    pub fn try_recv<R>(&self, read: impl FnOnce(&[u8]) -> R) -> Result<Option<R>> {
        let api = self.adapter.api;
        let mut len = 0;
        // SAFETY: Wintun returns `len` readable bytes, valid until released.
        unsafe {
            let p = (api.receive)(self.raw, &mut len);
            if p.is_null() {
                return match GetLastError() {
                    ERROR_NO_MORE_ITEMS => Ok(None),
                    code => Err(Error::from_raw_os_error(code as i32)),
                };
            }
            let r = read(std::slice::from_raw_parts(p, len as usize));
            (api.release)(self.raw, p);
            Ok(Some(r))
        }
    }

    /// Waits for packets. Returns false once [`shutdown`](Self::shutdown) was called.
    pub fn wait(&self) -> bool {
        // The stop event comes first: it wins when both are signalled.
        let events = [self.stop, self.readable];
        // SAFETY: both handles stay open while the session exists.
        unsafe { WaitForMultipleObjects(2, events.as_ptr(), 0, INFINITE) == WAIT_OBJECT_0 + 1 }
    }

    /// Hands Windows one packet of `len` bytes, written by `fill`. If the ring is full the packet
    /// is lost, as on a busy network; TCP then sends it again.
    pub fn send_with(&self, len: usize, fill: &mut dyn FnMut(&mut [u8])) {
        let api = self.adapter.api;
        // SAFETY: Wintun returns `len` writable bytes, handed back by `send`.
        unsafe {
            let p = (api.allocate)(self.raw, len as u32);
            if p.is_null() {
                fill(&mut vec![0; len]);
                return;
            }
            fill(std::slice::from_raw_parts_mut(p, len));
            (api.send)(self.raw, p);
        }
    }

    /// Makes [`wait`](Self::wait) return false, now and from then on.
    pub fn shutdown(&self) {
        // SAFETY: the handle stays open while the session exists.
        unsafe { SetEvent(self.stop) };
    }
}

impl Drop for Session {
    fn drop(&mut self) {
        // SAFETY: dropping means no thread uses the session any more.
        unsafe {
            (self.adapter.api.end)(self.raw);
            CloseHandle(self.stop);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn embedded_driver_is_the_official_one_and_loads() {
        assert_eq!(hash(DLL), DLL_SHA256);
        ready().unwrap();
    }

    #[test]
    fn a_damaged_copy_is_replaced() {
        let dir = std::env::temp_dir().join(format!("netcombine-wintun-{}", std::process::id()));
        fs::create_dir_all(&dir).unwrap();
        fs::write(dir.join("wintun.dll"), b"broken").unwrap();
        assert_eq!(hash(&fs::read(install_to(&dir).unwrap()).unwrap()), DLL_SHA256);
        fs::remove_dir_all(&dir).unwrap();
    }

    /// Takes over this PC's traffic for a moment and gives it back.
    #[test]
    #[ignore = "needs administrator rights and interrupts the internet"]
    fn windows_sends_its_traffic_into_the_adapter() {
        use crate::win::routes;
        use std::time::{Duration, Instant};
        let adapter = Adapter::create().unwrap();
        let session = adapter.start().unwrap();
        routes::configure(adapter.luid, &[[1, 1, 1, 1].into()]).unwrap();
        assert!(routes::active(adapter.luid));
        let socket = std::net::UdpSocket::bind("0.0.0.0:0").unwrap();
        let end = Instant::now() + Duration::from_secs(10);
        let mut found = false;
        while !found && Instant::now() < end {
            // The address is reserved for examples; the packet goes nowhere.
            let _ = socket.send_to(b"hello", "203.0.113.7:9");
            std::thread::sleep(Duration::from_millis(50));
            while let Some(hit) = session.try_recv(|p| p.len() > 20 && p[16..20] == [203, 0, 113, 7]).unwrap() {
                found |= hit;
            }
        }
        let luid = adapter.luid;
        drop((session, adapter));
        assert!(found, "no packet arrived");
        assert!(!routes::active(luid), "the routes stayed behind");
    }
}
