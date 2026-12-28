//! Per-turn WebSocket observer created on each outbound `response.create` frame.

use std::time::Instant;

use super::accumulator::TurnAccumulator;
use super::obs_ctx::ObsCtx;
use super::WireTap;

pub struct WsTurnTap {
    tap: WireTap,
    acc: Option<TurnAccumulator>,
}

impl WsTurnTap {
    pub fn new(
        tap: WireTap,
        ctx: ObsCtx,
        connect_ms: Option<u64>,
        initial_turn_state: Option<String>,
        initial_models_etag: Option<String>,
    ) -> Option<Self> {
        if !tap.is_enabled() {
            return None;
        }
        let now = Instant::now();
        Some(Self {
            tap,
            acc: Some(TurnAccumulator::new(
                "ws",
                101,
                ctx,
                now,
                now,
                connect_ms,
                initial_turn_state,
                initial_models_etag,
            )),
        })
    }

    pub fn with_ws_conn_id(mut self, ws_conn_id: Option<String>) -> Self {
        if let Some(ref mut acc) = self.acc {
            acc.ws_conn_id = ws_conn_id;
        }
        self
    }

    pub fn mark_interrupt_requested(&mut self, response_id: &str) {
        if let Some(ref mut acc) = self.acc {
            if acc.response_id.as_deref() == Some(response_id) || acc.response_id.is_none() {
                acc.interrupt_requested = true;
            }
        }
    }

    /// Observes one upstream WebSocket JSON text message. Returns `true` and
    /// immediately emits `"kind": "turn_done"` if this message terminated the turn.
    pub fn observe_message(&mut self, text: &str) -> bool {
        let is_terminal = match self.acc {
            Some(ref mut acc) => acc.observe_payload(None, text, &self.tap),
            None => return true,
        };
        if is_terminal {
            if let Some(acc) = self.acc.take() {
                self.tap.emit_turn_done(acc.into_event("completed"));
            }
            return true;
        }
        false
    }

    pub fn finish_aborted(&mut self, upstream_gone: bool) {
        if let Some(acc) = self.acc.take() {
            let fallback = if upstream_gone && !acc.interrupt_requested {
                "failed"
            } else {
                "interrupted"
            };
            self.tap.emit_turn_done(acc.into_event(fallback));
        }
    }
}
