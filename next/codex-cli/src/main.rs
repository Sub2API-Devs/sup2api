mod client_metadata_shuffle;
mod custom_ca;
mod encrypted_rectify;
mod header_order;
mod http_client;
mod json_scan;
mod net_policy;
mod os_family;
#[cfg(test)]
mod proxy_dns_tests;
mod scope;
mod server;
mod sse_terminal;
mod standalone;
mod stream_decode;
mod turn_anchor;
mod wire_tap;
mod ws_relay;
mod ws_upstream;
mod zstd_frame;

use std::process::ExitCode;
use std::time::Duration;

/// How long exit waits for leftover blocking work. `serve` keeps a read on stdin
/// pending until the parent closes the pipe, and an unbounded runtime drop would
/// wait for that read after SIGTERM/SIGINT.
const RUNTIME_SHUTDOWN_TIMEOUT: Duration = Duration::from_millis(200);

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let runtime = match tokio::runtime::Builder::new_multi_thread()
        .enable_all()
        .build()
    {
        Ok(runtime) => runtime,
        Err(err) => {
            eprintln!("sub2api-codex-cli: start async runtime: {err}");
            return ExitCode::from(1);
        }
    };
    let code = runtime.block_on(standalone::cli::run_cli(args));
    runtime.shutdown_timeout(RUNTIME_SHUTDOWN_TIMEOUT);
    code
}
