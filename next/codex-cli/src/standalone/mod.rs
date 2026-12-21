//! Standalone CLI modules (`login`, `status`, `logout`, `test`, `quota`,
//! `reset-credits`, `responses`, `gateway`, `request`, `version`, `help`).
//!
//! Completely isolated from the stateless `serve` bridge (`crate::server`,
//! `crate::http_client`, `crate::ws_upstream`, `crate::ws_relay`, `crate::wire_tap`).

pub mod auth;
pub mod cli;
pub mod cookies;
pub mod env_info;
pub mod help;
pub mod http_client;
pub mod local_gateway;
pub mod reasoning_cache;
pub mod session_pool;
pub mod turn_state;
pub mod wham;
pub mod wire;
