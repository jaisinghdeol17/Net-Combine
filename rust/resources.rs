// Shared by both build scripts: icon, version information and the request for administrator rights.
#[allow(dead_code)]
#[path = "src/logo.rs"]
mod logo;

pub fn embed(binary: &str, name: &str, file: &str) {
    use std::{env, fs, path::PathBuf};
    if env::var("CARGO_CFG_WINDOWS").is_err() {
        return;
    }
    let out = PathBuf::from(env::var("OUT_DIR").unwrap());
    let icon = out.join("app.ico");
    fs::write(&icon, logo::ico(&[16, 24, 32, 48, 256])).unwrap();
    // Test builds run without administrator rights; only release builds need them.
    let level = if env::var("PROFILE").unwrap() == "release" { "requireAdministrator" } else { "asInvoker" };
    let version = env::var("CARGO_PKG_VERSION").unwrap();
    let manifest = format!(
        r#"<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<assembly xmlns="urn:schemas-microsoft-com:asm.v1" manifestVersion="1.0">
  <assemblyIdentity version="{version}.0" name="{binary}" type="win32"/>
  <description>{name}</description>
  <trustInfo xmlns="urn:schemas-microsoft-com:asm.v3">
    <security><requestedPrivileges>
      <requestedExecutionLevel level="{level}" uiAccess="false"/>
    </requestedPrivileges></security>
  </trustInfo>
  <compatibility xmlns="urn:schemas-microsoft-com:compatibility.v1"><application>
    <supportedOS Id="{{8e0f7a12-bfb3-4fe8-b9a5-48fd50a15a9a}}"/>
  </application></compatibility>
  <application xmlns="urn:schemas-microsoft-com:asm.v3"><windowsSettings>
    <dpiAwareness xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">PerMonitorV2</dpiAwareness>
    <longPathAware xmlns="http://schemas.microsoft.com/SMI/2016/WindowsSettings">true</longPathAware>
  </windowsSettings></application>
</assembly>"#
    );
    winresource::WindowsResource::new()
        .set_icon(icon.to_str().unwrap())
        .set_manifest(&manifest)
        .set_language(0x0409)
        .set("FileDescription", name)
        .set("ProductName", "NetCombine")
        .set("CompanyName", "jaisinghdeol17")
        .set("LegalCopyright", "Copyright (c) 2026 jaisinghdeol17")
        .set("OriginalFilename", file)
        .set("InternalName", file)
        .compile_for(binary)
        .unwrap();
}
