const SWAP_WARNING_MB: u64 = 1_024;

pub fn report() {
    let meminfo = std::fs::read_to_string("/proc/meminfo").unwrap_or_default();
    let kb = |key: &str| {
        meminfo
            .lines()
            .find_map(|line| {
                line.strip_prefix(key)?
                    .split_whitespace()
                    .next()?
                    .parse::<u64>()
                    .ok()
            })
            .unwrap_or(0)
    };
    let swap_mb = kb("SwapTotal:").saturating_sub(kb("SwapFree:")) / 1_024;
    println!(
        "machine: memory {} GB total, {} GB available, swap {swap_mb} MB used",
        kb("MemTotal:") / 1_048_576,
        kb("MemAvailable:") / 1_048_576,
    );
    if swap_mb > SWAP_WARNING_MB {
        println!("warning: swap in use, results may be skewed");
    }
}
