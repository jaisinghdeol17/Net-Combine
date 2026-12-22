//! Reads the icon of a program.
use super::wide;
use std::ffi::OsStr;
use std::fs;
use std::path::Path;
use std::ptr;
use windows_sys::Win32::Graphics::Gdi::{
    BI_RGB, BITMAP, BITMAPINFO, BITMAPINFOHEADER, DIB_RGB_COLORS, DeleteObject, GetDC, GetDIBits, GetObjectW,
    HBITMAP, HDC, ReleaseDC,
};
use windows_sys::Win32::UI::Shell::{ExtractIconExW, SHFILEINFOW, SHGFI_ICON, SHGFI_LARGEICON, SHGetFileInfoW};
use windows_sys::Win32::UI::WindowsAndMessaging::{DestroyIcon, GetIconInfo, HICON, ICONINFO};

/// Width, height and RGBA pixels.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Image {
    pub width: usize,
    pub height: usize,
    pub rgba: Vec<u8>,
}

/// The icon of a program, wherever it keeps it: in the file, in a Store app's folder, or in the
/// main program of the folder it belongs to.
pub fn of_program(exe: &Path) -> Option<Image> {
    direct(exe).or_else(|| store_app(exe)).or_else(|| parent_program(exe))
}

fn direct(exe: &Path) -> Option<Image> {
    let path = wide(&exe.to_string_lossy());
    let mut icon: HICON = ptr::null_mut();
    // SAFETY: the path is NUL-terminated, and every icon received is destroyed.
    unsafe {
        ExtractIconExW(path.as_ptr(), 0, &mut icon, ptr::null_mut(), 1);
        if icon.is_null() {
            let mut info = SHFILEINFOW::default();
            let size = size_of::<SHFILEINFOW>() as u32;
            SHGetFileInfoW(path.as_ptr(), 0, &mut info, size, SHGFI_ICON | SHGFI_LARGEICON);
            icon = info.hIcon;
        }
        if icon.is_null() {
            return None;
        }
        let image = pixels(icon);
        DestroyIcon(icon);
        image
    }
}

/// # Safety
/// `icon` must be a valid icon.
unsafe fn pixels(icon: HICON) -> Option<Image> {
    // SAFETY: the bitmaps and the screen's drawing context are released before returning.
    unsafe {
        let mut info = ICONINFO::default();
        if GetIconInfo(icon, &mut info) == 0 {
            return None;
        }
        let dc = GetDC(ptr::null_mut());
        let image = combine(dc, &info);
        ReleaseDC(ptr::null_mut(), dc);
        DeleteObject(info.hbmColor);
        DeleteObject(info.hbmMask);
        image
    }
}

unsafe fn combine(dc: HDC, info: &ICONINFO) -> Option<Image> {
    // SAFETY: `info` holds live bitmaps, and the buffer passed on matches the size asked for.
    unsafe {
        let mut bm = BITMAP::default();
        if GetObjectW(info.hbmColor, size_of::<BITMAP>() as i32, (&raw mut bm).cast()) == 0 {
            return None;
        }
        let (w, h) = (usize::try_from(bm.bmWidth).ok()?, usize::try_from(bm.bmHeight).ok()?);
        if w == 0 || h == 0 || w > 256 || h > 256 {
            return None;
        }
        let mut px = read(dc, info.hbmColor, w, h)?;
        let old_style = px.chunks(4).all(|p| p[3] == 0);
        let mask = if old_style { read(dc, info.hbmMask, w, h) } else { None };
        for (i, p) in px.chunks_mut(4).enumerate() {
            p.swap(0, 2);
            if old_style {
                // Icons without transparency use a black-and-white mask instead.
                p[3] = if mask.as_ref().is_some_and(|m| m[i * 4] > 127) { 0 } else { 255 };
            }
        }
        Some(Image { width: w, height: h, rgba: px })
    }
}

unsafe fn read(dc: HDC, bitmap: HBITMAP, w: usize, h: usize) -> Option<Vec<u8>> {
    let mut info = BITMAPINFO {
        bmiHeader: BITMAPINFOHEADER {
            biSize: size_of::<BITMAPINFOHEADER>() as u32,
            biWidth: w as i32,
            biHeight: -(h as i32), // top row first
            biPlanes: 1,
            biBitCount: 32,
            biCompression: BI_RGB,
            ..Default::default()
        },
        ..Default::default()
    };
    let mut px = vec![0; w * h * 4];
    // SAFETY: the buffer holds `h` rows of `w` four-byte pixels.
    let rows = unsafe { GetDIBits(dc, bitmap, 0, h as u32, px.as_mut_ptr().cast(), &mut info, DIB_RGB_COLORS) };
    (rows != 0).then_some(px)
}

fn store_app(exe: &Path) -> Option<Image> {
    let assets = exe.parent()?.join("Assets");
    const PREFERRED: [&str; 8] = [
        "Square44x44Logo.altform-unplated_targetsize-48.png",
        "Square44x44Logo.altform-unplated_targetsize-32.png",
        "Square44x44Logo.scale-200.png",
        "Square44x44Logo.png",
        "AppIcon.png",
        "StoreLogo.scale-200.png",
        "StoreLogo.png",
        "Square150x150Logo.scale-200.png",
    ];
    if let Some(i) = PREFERRED.iter().find_map(|n| png_file(&assets.join(n))) {
        return Some(i);
    }
    fs::read_dir(assets).ok()?.flatten().map(|e| e.path()).find_map(|p| {
        let name = p.file_name()?.to_string_lossy().to_lowercase();
        let likely = name.ends_with(".png")
            && ["44x44", "logo", "icon"].iter().any(|k| name.contains(k))
            && !name.contains("splash");
        likely.then(|| png_file(&p)).flatten()
    })
}

fn png_file(path: &Path) -> Option<Image> {
    let mut d = png::Decoder::new(std::io::BufReader::new(fs::File::open(path).ok()?));
    d.set_transformations(png::Transformations::normalize_to_color8() | png::Transformations::ALPHA);
    let mut r = d.read_info().ok()?;
    let mut buf = vec![0; r.output_buffer_size().filter(|n| *n <= 16 << 20)?];
    let info = r.next_frame(&mut buf).ok()?;
    let rgba = match info.color_type {
        png::ColorType::Rgba => buf,
        png::ColorType::GrayscaleAlpha => buf.chunks(2).flat_map(|p| [p[0], p[0], p[0], p[1]]).collect(),
        _ => return None,
    };
    Some(Image { width: info.width as usize, height: info.height as usize, rgba })
}

/// Helper programs often have no icon; the program they belong to is a folder or two up.
fn parent_program(exe: &Path) -> Option<Image> {
    exe.parent()?.ancestors().skip(1).take(3).filter(|d| d.parent().is_some()).find_map(|dir| {
        let mut exes: Vec<_> = fs::read_dir(dir)
            .ok()?
            .flatten()
            .map(|e| e.path())
            .filter(|p| p.extension().is_some_and(|e| e.eq_ignore_ascii_case("exe")))
            .filter(|p| {
                let n = p.file_name().unwrap_or_default().to_string_lossy().to_lowercase();
                !["unins", "update", "crash"].iter().any(|k| n.contains(k))
            })
            .collect();
        // Steam\steam.exe comes before anything else in Steam.
        let same = |p: &Path| p.file_stem().map(OsStr::to_ascii_lowercase) == dir.file_name().map(OsStr::to_ascii_lowercase);
        exes.sort_by_key(|p| !same(p));
        exes.iter().take(8).find_map(|p| direct(p))
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn reads_a_windows_programs_icon() {
        let i = of_program(Path::new(r"C:\Windows\explorer.exe")).unwrap();
        assert_eq!(i.rgba.len(), i.width * i.height * 4);
        assert!(i.rgba.chunks(4).any(|p| p[3] == 255) && i.rgba.chunks(4).any(|p| p[3] == 0));
    }

    #[test]
    fn a_missing_program_has_no_icon() {
        assert!(store_app(Path::new(r"C:\nope\nope.exe")).is_none());
    }
}
