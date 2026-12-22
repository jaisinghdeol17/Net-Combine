//! "Start with Windows".
//!
//! NetCombine needs administrator rights, and only a scheduled task can start such a program at
//! sign-in without a permission prompt every time.
use crate::win::sys::{current_user_sid, run_hidden};
use std::path::Path;
use std::{env, fs, io};

const TASK: &str = "NetCombine";
/// Tells NetCombine to start in the tray.
pub const TRAY_ARG: &str = "--tray";

fn schtasks(args: &[&str]) -> io::Result<()> {
    let out = run_hidden("schtasks.exe", args)?;
    if out.status.success() {
        return Ok(());
    }
    let why = String::from_utf8_lossy(if out.stderr.is_empty() { &out.stdout } else { &out.stderr }).trim().to_string();
    Err(io::Error::other(why))
}

pub fn enabled() -> bool {
    exists(TASK)
}

fn exists(task: &str) -> bool {
    schtasks(&["/Query", "/TN", task]).is_ok()
}

pub fn enable(exe: &Path) -> io::Result<()> {
    register(TASK, exe, "HighestAvailable")
}

fn register(task: &str, exe: &Path, level: &str) -> io::Result<()> {
    let xml = task_xml(exe, &current_user_sid()?, level);
    let file = env::temp_dir().join(format!("NetCombine-autostart-{}.xml", std::process::id()));
    // The task tool expects UTF-16 with a byte-order mark.
    let utf16: Vec<u8> = "\u{feff}".encode_utf16().chain(xml.encode_utf16()).flat_map(u16::to_le_bytes).collect();
    fs::write(&file, utf16)?;
    let r = schtasks(&["/Create", "/TN", task, "/XML", &file.to_string_lossy(), "/F"]);
    let _ = fs::remove_file(file);
    r
}

pub fn disable() -> io::Result<()> {
    remove(TASK)
}

fn remove(task: &str) -> io::Result<()> {
    if exists(task) { schtasks(&["/Delete", "/TN", task, "/F"]) } else { Ok(()) }
}

fn escape(s: &str) -> String {
    s.replace('&', "&amp;").replace('<', "&lt;").replace('>', "&gt;").replace('"', "&quot;").replace('\'', "&apos;")
}

fn task_xml(exe: &Path, sid: &str, level: &str) -> String {
    let path = escape(&exe.to_string_lossy());
    let dir = escape(&exe.parent().unwrap_or(exe).to_string_lossy());
    let sid = escape(sid);
    format!(
        r#"<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo>
    <Author>NetCombine</Author>
    <Description>Starts NetCombine in the system tray when you sign in. Turn off with "Start with Windows" in NetCombine's tray menu.</Description>
  </RegistrationInfo>
  <Triggers>
    <LogonTrigger>
      <Enabled>true</Enabled>
      <UserId>{sid}</UserId>
      <Delay>PT10S</Delay>
    </LogonTrigger>
  </Triggers>
  <Principals>
    <Principal id="Author">
      <UserId>{sid}</UserId>
      <LogonType>InteractiveToken</LogonType>
      <RunLevel>{level}</RunLevel>
    </Principal>
  </Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <AllowHardTerminate>true</AllowHardTerminate>
    <StartWhenAvailable>false</StartWhenAvailable>
    <RunOnlyIfNetworkAvailable>false</RunOnlyIfNetworkAvailable>
    <IdleSettings>
      <StopOnIdleEnd>false</StopOnIdleEnd>
      <RestartOnIdle>false</RestartOnIdle>
    </IdleSettings>
    <AllowStartOnDemand>true</AllowStartOnDemand>
    <Enabled>true</Enabled>
    <Hidden>false</Hidden>
    <RunOnlyIfIdle>false</RunOnlyIfIdle>
    <WakeToRun>false</WakeToRun>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <Priority>5</Priority>
  </Settings>
  <Actions Context="Author">
    <Exec>
      <Command>"{path}"</Command>
      <Arguments>{TRAY_ARG}</Arguments>
      <WorkingDirectory>{dir}</WorkingDirectory>
    </Exec>
  </Actions>
</Task>
"#
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn paths_are_escaped() {
        let x = task_xml(Path::new(r"C:\A & B\NetCombine.exe"), "S-1-5-21-1", "HighestAvailable");
        assert!(x.contains(r#"<Command>"C:\A &amp; B\NetCombine.exe"</Command>"#));
        assert!(x.contains(r"<WorkingDirectory>C:\A &amp; B</WorkingDirectory>"));
    }

    /// Registers a harmless test task under another name, then removes it.
    #[test]
    fn windows_accepts_the_task() {
        let task = format!("NetCombine test {}", std::process::id());
        match register(&task, Path::new(r"C:\Windows\System32\where.exe"), "LeastPrivilege") {
            Ok(()) => {
                assert!(exists(&task));
                remove(&task).unwrap();
                assert!(!exists(&task));
            }
            // Creating sign-in tasks needs administrator rights on some PCs.
            Err(e) => assert!(e.to_string().to_lowercase().contains("denied"), "{e}"),
        }
    }
}
