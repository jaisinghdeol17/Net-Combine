//! The session log: shown in the app and kept in `netcombine.log`.
use crate::config::data_dir;
use crate::win::sys::local_time;
use std::collections::VecDeque;
use std::fs::{self, File, OpenOptions};
use std::io::Write;
use std::path::Path;
use std::sync::Mutex;

const KEEP_LINES: usize = 200;
const MAX_FILE: u64 = 512 * 1024;

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Entry {
    /// Hours, minutes and seconds.
    pub time: String,
    pub level: &'static str,
    pub message: String,
}

pub struct Log(Mutex<(VecDeque<Entry>, Option<File>)>);

impl Log {
    pub fn open() -> Self {
        Self::at(&data_dir())
    }

    fn at(dir: &Path) -> Self {
        let path = dir.join("netcombine.log");
        let _ = fs::create_dir_all(dir);
        if fs::metadata(&path).is_ok_and(|m| m.len() > MAX_FILE) {
            let _ = fs::rename(&path, dir.join("netcombine.old.log"));
        }
        let file = OpenOptions::new().create(true).append(true).open(path).ok();
        Self(Mutex::new((VecDeque::new(), file)))
    }

    pub fn add(&self, level: &'static str, message: impl Into<String>) {
        let (t, message) = (local_time(), message.into());
        let time = format!("{:02}:{:02}:{:02}", t.wHour, t.wMinute, t.wSecond);
        let mut g = self.0.lock().unwrap();
        if let Some(f) = &mut g.1 {
            let (y, m, d, ms) = (t.wYear, t.wMonth, t.wDay, t.wMilliseconds);
            let _ = writeln!(f, "{y}-{m:02}-{d:02} {time}.{ms:03} [{level}] {message}");
        }
        g.0.push_back(Entry { time, level, message });
        if g.0.len() > KEEP_LINES {
            g.0.pop_front();
        }
    }

    pub fn entries(&self) -> Vec<Entry> {
        self.0.lock().unwrap().0.iter().cloned().collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn lines_are_dated_and_a_large_file_is_set_aside() {
        let dir = std::env::temp_dir().join(format!("netcombine-log-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(&dir).unwrap();
        fs::write(dir.join("netcombine.log"), vec![b'x'; MAX_FILE as usize + 1]).unwrap();
        let log = Log::at(&dir);
        for i in 0..KEEP_LINES + 5 {
            log.add("info", format!("line {i}"));
        }
        assert_eq!(log.entries().len(), KEEP_LINES);
        let text = fs::read_to_string(dir.join("netcombine.log")).unwrap();
        assert!(text.starts_with("20") && text.contains("[info] line 0\n"), "{}", &text[..60]);
        assert!(dir.join("netcombine.old.log").exists());
        drop(log);
        fs::remove_dir_all(&dir).unwrap();
    }
}
