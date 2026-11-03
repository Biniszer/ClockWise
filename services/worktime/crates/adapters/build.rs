fn main() -> Result<(), Box<dyn std::error::Error>> {
    let root = "../../../../contracts/proto";
    let files = [
        "clockwise/worktime/v1/report_result.proto",
        "clockwise/organization/v1/organization.proto",
        "clockwise/attendance/v1/attendance.proto",
    ];
    println!("cargo:rerun-if-changed={root}");
    let descriptors = protox::compile(files, [root])?;
    prost_build::Config::new().compile_fds(descriptors)?;
    Ok(())
}
