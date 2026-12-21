//! Bounded streaming WhatWG EventSource (`text/event-stream`) block assembler.

#[derive(Default)]
pub(crate) struct SseEventAssembler {
    line_buf: Vec<u8>,
    discarding_oversized_line: bool,
    event_name: String,
    data_buf: String,
    has_data: bool,
    event_corrupted: bool,
}

impl SseEventAssembler {
    pub(crate) fn clear(&mut self) {
        self.line_buf.clear();
        self.discarding_oversized_line = false;
        self.event_name.clear();
        self.data_buf.clear();
        self.has_data = false;
        self.event_corrupted = false;
    }

    fn mark_corrupted(&mut self) {
        self.data_buf.clear();
        self.event_corrupted = true;
    }

    pub(crate) fn feed_chunk<F>(&mut self, chunk: &[u8], max_bytes: usize, mut on_event: F)
    where
        F: FnMut(&str, &str) -> bool,
    {
        let mut rem = chunk;
        while !rem.is_empty() {
            if self.discarding_oversized_line {
                let Some(nl) = rem.iter().position(|&b| b == b'\n') else {
                    return;
                };
                self.discarding_oversized_line = false;
                rem = &rem[nl + 1..];
                continue;
            }

            let Some(nl) = rem.iter().position(|&b| b == b'\n') else {
                if self.line_buf.len() + rem.len() <= max_bytes {
                    self.line_buf.extend_from_slice(rem);
                } else {
                    self.line_buf.clear();
                    self.discarding_oversized_line = true;
                    self.mark_corrupted();
                }
                return;
            };

            let segment = &rem[..nl];
            rem = &rem[nl + 1..];
            if self.feed_complete_segment(segment, max_bytes, &mut on_event) {
                return;
            }
        }
    }

    fn feed_complete_segment<F>(
        &mut self,
        segment: &[u8],
        max_bytes: usize,
        on_event: &mut F,
    ) -> bool
    where
        F: FnMut(&str, &str) -> bool,
    {
        if self.line_buf.is_empty() {
            if segment.len() > max_bytes {
                self.mark_corrupted();
                return false;
            }
            return self.process_line(segment, max_bytes, on_event);
        }
        if self.line_buf.len() + segment.len() > max_bytes {
            self.line_buf.clear();
            self.mark_corrupted();
            return false;
        }
        let mut owned = std::mem::take(&mut self.line_buf);
        owned.extend_from_slice(segment);
        let stop = self.process_line(&owned, max_bytes, on_event);
        owned.clear();
        self.line_buf = owned;
        stop
    }

    fn process_line<F>(&mut self, raw_line: &[u8], max_bytes: usize, on_event: &mut F) -> bool
    where
        F: FnMut(&str, &str) -> bool,
    {
        let line = raw_line.strip_suffix(b"\r").unwrap_or(raw_line);
        if line.is_empty() {
            let had_data = std::mem::replace(&mut self.has_data, false);
            let corrupted = std::mem::replace(&mut self.event_corrupted, false);
            let ev_name = std::mem::take(&mut self.event_name);
            let data = std::mem::take(&mut self.data_buf);
            if had_data && !corrupted {
                return on_event(&ev_name, &data);
            }
            return false;
        }
        if line.starts_with(b":") || self.event_corrupted {
            return false;
        }
        let Ok(s) = std::str::from_utf8(line) else {
            self.mark_corrupted();
            return false;
        };
        let (field, raw_val) = match s.split_once(':') {
            Some((f, v)) => (f, v.strip_prefix(' ').unwrap_or(v)),
            None => (s, ""),
        };
        match field {
            "event" => {
                self.event_name.clear();
                self.event_name.push_str(raw_val.trim());
            }
            "data" => {
                let added = raw_val.len() + usize::from(self.has_data);
                if self.data_buf.len() + added > max_bytes {
                    self.mark_corrupted();
                } else {
                    if self.has_data {
                        self.data_buf.push('\n');
                    }
                    self.data_buf.push_str(raw_val);
                    self.has_data = true;
                }
            }
            _ => {}
        }
        false
    }

    /// WhatWG HTML Living Standard §9.2.6 ("Interpreting an event stream"):
    /// once EOF is reached, any pending data not terminated by a blank line
    /// (`\n\n` / `\r\n\r\n`) must be discarded without dispatching an incomplete event.
    pub(crate) fn flush_eof(&mut self) {
        self.clear();
    }
}
