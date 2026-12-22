#[path = "../resources.rs"]
mod resources;

use std::io::Write;
use std::path::PathBuf;
use std::{env, fs};

/// Packs the finished NetCombine.exe (path in NETCOMBINE_EXE) into Setup.
fn main() {
    println!("cargo:rerun-if-changed=../resources.rs");
    println!("cargo:rerun-if-changed=../src/logo.rs");
    println!("cargo:rerun-if-env-changed=NETCOMBINE_EXE");
    resources::embed("netcombine-setup", "NetCombine Setup", "NetCombine-Setup.exe");

    let mut packed = Vec::new();
    if let Some(exe) = env::var_os("NETCOMBINE_EXE") {
        println!("cargo:rerun-if-changed={}", exe.display());
        let mut gz = flate2::write::GzEncoder::new(Vec::new(), flate2::Compression::best());
        gz.write_all(&fs::read(exe).expect("NETCOMBINE_EXE can be read")).unwrap();
        packed = gz.finish().unwrap();
    }
    fs::write(PathBuf::from(env::var("OUT_DIR").unwrap()).join("payload.gz"), packed).unwrap();
}
