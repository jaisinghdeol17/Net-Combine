include!("resources.rs");

fn main() {
    println!("cargo:rerun-if-changed=resources.rs");
    println!("cargo:rerun-if-changed=src/logo.rs");
    embed("netcombine", "NetCombine", "NetCombine.exe");
}
