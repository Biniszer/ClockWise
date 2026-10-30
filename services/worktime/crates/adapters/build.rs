fn main() -> Result<(), Box<dyn std::error::Error>> {
    let root = "../../../../contracts/proto";
    let file = "clockwise/worktime/v1/report_result.proto";
    println!("cargo:rerun-if-changed={root}");
    let descriptors = protox::compile([file], [root])?;
    prost_build::Config::new().compile_fds(descriptors)?;
    Ok(())
}
