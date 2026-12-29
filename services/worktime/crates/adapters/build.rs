fn main() -> Result<(), Box<dyn std::error::Error>> {
    let root = "../../../../contracts/proto";
    let files = [
        "clockwise/worktime/v1/report_result.proto",
        "clockwise/worktime/v1/time_bank.proto",
        "clockwise/worktime/v1/period_norms.proto",
        "clockwise/worktime/v1/closings.proto",
        "clockwise/organization/v1/organization.proto",
        "clockwise/attendance/v1/attendance.proto",
        "clockwise/schedules/v1/schedules.proto",
        "clockwise/absences/v1/absences.proto",
        "clockwise/reports/v1/reports.proto",
    ];
    println!("cargo:rerun-if-changed={root}");
    let descriptors = protox::compile(files, [root])?;
    prost_build::Config::new().compile_fds(descriptors)?;
    Ok(())
}
