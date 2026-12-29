//! Turns a bridge call's metadata into the upstream request spec.

use crate::http_client::{is_internal_sub2api_header, HttpRequestSpec};
use crate::wire_tap;

pub(crate) fn build_bridge_request_spec(
    mut spec: HttpRequestSpec,
    strip_internal_headers: bool,
) -> (HttpRequestSpec, wire_tap::ObsCtx) {
    spec.from_bridge = true;
    let obs_ctx = wire_tap::ObsCtx::from_spec(&spec);
    let has_explicit_scope = spec
        .cookie_scope
        .as_deref()
        .is_some_and(|s| !s.trim().is_empty());
    if !has_explicit_scope {
        if obs_ctx.account_id > 0 {
            spec.cookie_scope = Some(format!("acct:{}", obs_ctx.account_id));
        } else {
            let has_auth = spec.headers.iter().any(|(k, v)| {
                k.trim().eq_ignore_ascii_case("authorization") && !v.trim().is_empty()
            });
            if !has_auth {
                spec.ephemeral = true;
            }
        }
    }
    if strip_internal_headers {
        spec.headers.retain(|(k, _)| !is_internal_sub2api_header(k));
    }
    (spec, obs_ctx)
}
