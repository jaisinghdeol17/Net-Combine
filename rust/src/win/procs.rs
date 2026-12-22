//! Finds which program owns a connection.
use std::collections::HashMap;
use std::net::{Ipv4Addr, SocketAddrV4};
use std::path::Path;
use std::time::{Duration, Instant};
use windows_sys::Win32::Foundation::{CloseHandle, ERROR_INSUFFICIENT_BUFFER, INVALID_HANDLE_VALUE};
use windows_sys::Win32::NetworkManagement::IpHelper::{
    GetExtendedTcpTable, GetExtendedUdpTable, MIB_TCP_STATE_ESTAB, MIB_TCPROW_OWNER_PID, MIB_UDPROW_OWNER_PID,
    TCP_TABLE_OWNER_PID_ALL, UDP_TABLE_OWNER_PID,
};
use windows_sys::Win32::Networking::WinSock::AF_INET;
use windows_sys::Win32::System::Diagnostics::ToolHelp::{
    CreateToolhelp32Snapshot, PROCESSENTRY32W, Process32FirstW, Process32NextW, TH32CS_SNAPPROCESS,
};
use windows_sys::Win32::System::Threading::{
    OpenProcess, PROCESS_QUERY_LIMITED_INFORMATION, QueryFullProcessImageNameW,
};

/// How long a socket table keeps answering for the ports it contains.
const TABLE_TTL: Duration = Duration::from_secs(2);
/// How long a program's path is trusted; process numbers get reused.
const PATH_TTL: Duration = Duration::from_secs(30);

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Program {
    pub name: String,
    pub path: String,
}

struct SocketRow {
    addr: SocketAddrV4,
    pid: u32,
    established: bool,
}

/// Reads a Windows table that starts with a row count.
fn read_table<T: Copy>(call: impl Fn(*mut core::ffi::c_void, *mut u32) -> u32) -> Vec<T> {
    let mut size = 32 * 1024u32;
    for _ in 0..4 {
        // u32 elements keep the rows aligned.
        let mut buf = vec![0u32; (size as usize).div_ceil(4)];
        let mut len = (buf.len() * 4) as u32;
        match call(buf.as_mut_ptr().cast(), &mut len) {
            0 => {
                let fits = (buf.len() * 4 - 4) / size_of::<T>();
                let count = (buf[0] as usize).min(fits);
                // SAFETY: Windows filled `count` rows right after the count, all inside `buf`,
                // and every row type is made of u32 fields.
                return unsafe { std::slice::from_raw_parts(buf.as_ptr().add(1).cast::<T>(), count) }.to_vec();
            }
            ERROR_INSUFFICIENT_BUFFER => size = len + 4096,
            _ => break,
        }
    }
    Vec::new()
}

fn addr(ip: u32, port: u32) -> SocketAddrV4 {
    SocketAddrV4::new(Ipv4Addr::from(ip.to_ne_bytes()), u16::from_be(port as u16))
}

fn tcp_rows() -> Vec<SocketRow> {
    // SAFETY: the buffer and its size come from `read_table`.
    read_table::<MIB_TCPROW_OWNER_PID>(|b, n| unsafe {
        GetExtendedTcpTable(b, n, 0, u32::from(AF_INET), TCP_TABLE_OWNER_PID_ALL, 0)
    })
    .into_iter()
    .map(|r| SocketRow {
        addr: addr(r.dwLocalAddr, r.dwLocalPort),
        pid: r.dwOwningPid,
        established: r.dwState == MIB_TCP_STATE_ESTAB as u32,
    })
    .collect()
}

fn udp_rows() -> Vec<SocketRow> {
    // SAFETY: as above.
    read_table::<MIB_UDPROW_OWNER_PID>(|b, n| unsafe {
        GetExtendedUdpTable(b, n, 0, u32::from(AF_INET), UDP_TABLE_OWNER_PID, 0)
    })
    .into_iter()
    .map(|r| SocketRow { addr: addr(r.dwLocalAddr, r.dwLocalPort), pid: r.dwOwningPid, established: false })
    .collect()
}

#[derive(Default)]
struct Table {
    read_at: Option<Instant>,
    exact: HashMap<SocketAddrV4, u32>,
    by_port: HashMap<u16, u32>,
}

impl Table {
    fn find(&self, a: SocketAddrV4) -> Option<u32> {
        self.exact.get(&a).or_else(|| self.by_port.get(&a.port())).copied()
    }

    /// A burst of new connections costs one table read: any table read after a connection was
    /// seen is recent enough for it.
    fn lookup(&mut self, a: SocketAddrV4, seen: Instant, load: fn() -> Vec<SocketRow>) -> Option<u32> {
        if let Some(at) = self.read_at {
            let found = self.find(a);
            if (found.is_some() && at.elapsed() < TABLE_TTL) || at >= seen {
                return found;
            }
        }
        self.read_at = Some(Instant::now());
        self.exact.clear();
        self.by_port.clear();
        for r in load() {
            self.exact.insert(r.addr, r.pid);
            // Prefer a program listening on every address, else the first one on that port.
            if r.addr.ip().is_unspecified() {
                self.by_port.insert(r.addr.port(), r.pid);
            } else {
                self.by_port.entry(r.addr.port()).or_insert(r.pid);
            }
        }
        self.find(a)
    }
}

/// Looks up programs, remembering recent answers.
#[derive(Default)]
pub struct Resolver {
    tcp: Table,
    udp: Table,
    programs: HashMap<u32, (Instant, Option<Program>)>,
}

impl Resolver {
    pub fn tcp_owner(&mut self, local: SocketAddrV4, seen: Instant) -> Option<Program> {
        let pid = self.tcp.lookup(local, seen, tcp_rows)?;
        self.program(pid)
    }

    pub fn udp_owner(&mut self, local: SocketAddrV4, seen: Instant) -> Option<Program> {
        let pid = self.udp.lookup(local, seen, udp_rows)?;
        self.program(pid)
    }

    /// Programs with open connections right now and how many each has.
    pub fn connected_programs(&mut self) -> Vec<(Program, i64)> {
        let mut out: HashMap<String, (Program, i64)> = HashMap::new();
        for r in tcp_rows() {
            if !r.established || r.pid <= 4 || r.addr.ip().is_loopback() {
                continue;
            }
            if let Some(p) = self.program(r.pid) {
                out.entry(p.name.clone()).or_insert((p, 0)).1 += 1;
            }
        }
        out.into_values().collect()
    }

    fn program(&mut self, pid: u32) -> Option<Program> {
        if pid == 0 {
            return None;
        }
        if let Some((at, p)) = self.programs.get(&pid)
            && at.elapsed() < PATH_TTL
        {
            return p.clone();
        }
        let found = image_path(pid)
            .map(|path| Program { name: label(&path), path })
            // Protected programs hide their path but not their name.
            .or_else(|| process_names().remove(&pid).map(|n| Program { name: label(&n), path: String::new() }));
        self.programs.retain(|_, (at, _)| at.elapsed() < PATH_TTL);
        self.programs.insert(pid, (Instant::now(), found.clone()));
        found
    }
}

fn image_path(pid: u32) -> Option<String> {
    // SAFETY: the handle is checked and closed; the buffer length is passed along.
    unsafe {
        let h = OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, 0, pid);
        if h.is_null() {
            return None;
        }
        let mut buf = [0u16; 1024];
        let mut len = buf.len() as u32;
        let ok = QueryFullProcessImageNameW(h, 0, buf.as_mut_ptr(), &mut len);
        CloseHandle(h);
        (ok != 0).then(|| String::from_utf16_lossy(&buf[..len as usize]))
    }
}

fn process_names() -> HashMap<u32, String> {
    let mut out = HashMap::new();
    // SAFETY: the snapshot handle is checked and closed; dwSize is set as required.
    unsafe {
        let snap = CreateToolhelp32Snapshot(TH32CS_SNAPPROCESS, 0);
        if snap == INVALID_HANDLE_VALUE {
            return out;
        }
        let mut e = PROCESSENTRY32W { dwSize: size_of::<PROCESSENTRY32W>() as u32, ..Default::default() };
        let mut more = Process32FirstW(snap, &mut e);
        while more != 0 {
            let len = e.szExeFile.iter().position(|c| *c == 0).unwrap_or(e.szExeFile.len());
            out.insert(e.th32ProcessID, String::from_utf16_lossy(&e.szExeFile[..len]));
            more = Process32NextW(snap, &mut e);
        }
        CloseHandle(snap);
    }
    out
}

/// Whether a program file of this name runs, in any session.
pub fn is_running(exe: &str) -> bool {
    process_names().values().any(|n| n.eq_ignore_ascii_case(exe))
}

/// A friendly name for a program file.
fn label(exe: &str) -> String {
    let stem = Path::new(exe.trim()).file_stem().unwrap_or_default().to_string_lossy();
    match stem.to_lowercase().as_str() {
        "msedge" => "Edge".into(),
        "idman" => "IDM".into(),
        "language_server_windows_x64" | "language_server" => "Antigravity".into(),
        "svchost" => "Windows Host".into(),
        _ => {
            let mut c = stem.chars();
            c.next().map_or_else(String::new, |f| f.to_ascii_uppercase().to_string() + c.as_str())
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::{SocketAddr, TcpListener, UdpSocket};

    fn v4(a: SocketAddr) -> SocketAddrV4 {
        let SocketAddr::V4(a) = a else { panic!("not IPv4") };
        a
    }

    #[test]
    fn finds_this_program_by_its_sockets() {
        let me = std::env::current_exe().unwrap().to_string_lossy().to_string();
        let t = TcpListener::bind("127.0.0.1:0").unwrap();
        let u = UdpSocket::bind("127.0.0.1:0").unwrap();
        let mut r = Resolver::default();
        assert_eq!(r.tcp_owner(v4(t.local_addr().unwrap()), Instant::now()).unwrap().path, me);
        assert_eq!(r.udp_owner(v4(u.local_addr().unwrap()), Instant::now()).unwrap().path, me);
        r.connected_programs();
    }

    #[test]
    fn names_are_friendly() {
        assert_eq!(label(r"C:\x\msedge.exe"), "Edge");
        assert_eq!(label("chrome.exe"), "Chrome");
        assert_eq!(label(""), "");
        assert!(process_names().contains_key(&std::process::id()));
    }
}
