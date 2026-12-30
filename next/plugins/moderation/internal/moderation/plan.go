package moderation

import (
	"encoding/hex"
	"unicode/utf8"
)

// The plan of the chunks a request is sent in.

// planLimits are the chunking settings (CONTRACTS §72.4). mixed and urlImages
// are not settings: planUncached sets mixed for a flow in which some auditors
// take images and some do not (snapshot.mixedImages), and urlImages for one in
// which an auditor takes images by URL (snapshot.sendsURLImages). Only a mixed
// flow keeps the cached text of a request beside an image that is not cached
// and is sent (makePlan).
type planLimits struct {
	maxChars  int
	maxChunks int
	maxImages int
	mixed     bool
	urlImages bool
}

// plan is the chunks a request is moderated in: the segments not in the
// pass cache, in request order, packed into chunks of maxChars. A segment is
// in one chunk at most: buildRequest, given the same maxChars, cuts a longer
// text into segments that fit. Beyond maxChunks the first, the last and evenly
// spread chunks in between run (sampled); a segment of the others is not
// judged, and so not cached (settleVerdicts).
type plan struct {
	chunks []*chunk
	keys   [][32]byte
	trace  InputTrace
}

// InputTrace summarizes what a run moderated (events.trace.input).
type InputTrace struct {
	Segments      int  `json:"segments"`
	Cached        int  `json:"cached_segments,omitempty"`
	Chunks        int  `json:"chunks"`
	ChunksTotal   int  `json:"chunks_total"`
	Sampled       bool `json:"sampled,omitempty"`
	Images        int  `json:"images,omitempty"`
	DroppedImages int  `json:"dropped_images,omitempty"`
	Chars         int  `json:"chars"`
}

// maxImageBase64 drops an image larger than about 16 MiB (no auditor takes
// one, and it would only hold memory).
const maxImageBase64 = 22 << 20

// makePlan chunks the uncached segments of r.
//
// In a mixed flow (lim.mixed: some auditors take images, some do not) an
// image that is sent keeps the text of the request in the plan (fifth round):
// when r holds an image that is not cached as passed and will be put into a
// chunk (sendsImage), the text segments that are cached as passed are NOT
// left out. An image is then always judged together with the text of its
// request, whatever other requests have put into the cache. Otherwise the
// rule of settleVerdicts for an image only a hitting auditor received (let
// through, nothing stored, every time) breaks as soon as another request
// caches the text: the image is alone in its chunk, the auditor that gets it
// hits, the text-only reviewer has nothing to judge and is skipped, and the
// request that was let through is refused and replayed as a hit. What follows:
//
//   - A request without such an image is planned as before: every cached
//     segment is left out, and with nothing left there is no chunk and the
//     request is answered "pass (cached)" (planUncached). That includes a
//     request whose images are all cached as passed, one none of whose
//     uncached images is sent (input_max_images is 0, they are too large, or
//     they are URL images and no auditor of the flow takes those),
//     and every request of a flow that is not mixed (below).
//   - Cached images are still left out, and a cached HIT is found before any
//     plan is made (lookupVerdicts): the replay of a whole hit set does not
//     change.
//   - The kept text is chunked like text that is not cached. Chunk boundaries
//     come from the text alone (an image joins the chunk being filled), so
//     with the text kept the chunks are those of the request with an empty
//     cache; they differ only in the images they hold (a cached image is left
//     out, and input_max_images counts the ones that are not cached).
//   - input_max_chunks therefore counts the whole text of such a request, as
//     with an empty cache: which chunks are sampled (spread) depends on the
//     request alone and is the same every time, and under input_overflow =
//     block a pre request beyond the limit is refused every time - where a
//     request without such an image counts only what is not cached. A chunk
//     that is sampled out is not judged; an image in it stays uncached and
//     the next request is planned the same way.
//   - The cost: a request with such an image sends its text again although it
//     is cached, in every request for as long as the image is not cached as
//     passed - for good with an image that never is (a URL image in a flow
//     with an auditor that takes it, an image no auditor can take, an image
//     only a hitting auditor received).
//   - Storing (settleVerdicts) needs nothing new: when a chunk passes, its
//     kept text is stored as passed again like any other segment; when it
//     falls under the rule above (Trace.judgedUnpassedImage) nothing is
//     stored for it, and the pass its text has from another request is no
//     longer a way around that rule, because it does not take the text out of
//     the plan.
//   - Post timing plans here at enqueue, with what memory knows: an image only
//     the KV knows as passed counts as uncached and keeps the text. At
//     dequeue the worker asks the cache (with the KV) about every segment of
//     the chunks and leaves the ones that have passed out of them, by the rule
//     above: while an image to send has not passed, a mixed flow keeps the
//     text (moderation.leavePassed). With nothing left nothing runs. The
//     chunks are not packed again, and a sample is not drawn again.
//
// What stays (not a matter of the plan): a request that holds ONLY the image
// has no text for a reviewer, so the hit of the auditor that got the image
// stands and {image} is cached as a hit; every request with that image is
// then replayed as a hit, also one that was let through before.
//
// A flow that is not mixed does not keep the text (the owner's decision of
// 2026-11-10: the cost above was too high for every flow to pay - a request
// with an image that is never cached, a URL image above all, sent its whole
// text on every turn and could be refused under input_overflow = block). A
// flow without an image auditor has nothing to say about images. In a flow
// whose auditors all take images the reviewer gets the image the first
// auditor hit, so it judges the image too and its pass is stored for it. One
// case is left there, and accepted: an auditor that takes images may not get
// a particular one (a URL image, which only the OpenAI auditor takes; an
// image outside its limits; a redraw that was not ready; an upstream that
// refused the images). When another auditor got that image and hit, and the
// text is cached as passed by another request, the image is alone in its
// chunk, the reviewer has nothing to judge, and the request is refused where
// with an empty cache it was let through.
func (r *request) makePlan(lim planLimits, cached func([32]byte) bool) *plan {
	pl := &plan{keys: make([][32]byte, len(r.segs))}
	pl.trace.Segments = len(r.segs)
	var all []*chunk
	cur := &chunk{}
	flush := func() {
		if len(cur.parts) > 0 {
			all = append(all, cur)
		}
		cur = &chunk{}
	}
	images := 0
	keepText := cached != nil && r.sendsImage(lim, cached)
	for i := range r.segs {
		s := &r.segs[i]
		pl.keys[i] = s.key
		if cached != nil && cached(s.key) && (s.img != nil || !keepText) {
			pl.trace.Cached++
			continue
		}
		if s.img != nil {
			if images >= lim.maxImages || len(s.img.Data) > maxImageBase64 {
				pl.trace.DroppedImages++
				continue
			}
			images++
		} else if cur.runes > 0 && cur.runes+1+s.runes > lim.maxChars {
			flush()
		}
		cur.add(i, s)
	}
	flush()
	pl.trace.ChunksTotal = len(all)
	pl.chunks = all
	if n := len(all); n > lim.maxChunks && lim.maxChunks > 0 {
		pl.chunks = make([]*chunk, 0, lim.maxChunks)
		for _, i := range spread(n, lim.maxChunks) {
			pl.chunks = append(pl.chunks, all[i])
		}
		pl.trace.Sampled = true
	}
	for _, c := range pl.chunks {
		c.finish()
		pl.trace.Chars += utf8.RuneCountInString(c.in.Text)
		pl.trace.Images += len(c.in.Images)
	}
	pl.trace.Chunks = len(pl.chunks)
	return pl
}

// without leaves the segments of covered (hex keys: the hit sets of a replay,
// hit_replay = new_content) out of the chunks of the plan, and reports
// whether a chunk is left. A chunk keeps its place among the others; its
// Input is built again from what is left of it. The trace counts the images
// left out no more (one a flow without an image auditor dropped, dropImages,
// is no part and stays counted, as admit counts it).
func (pl *plan) without(covered map[string]bool) bool {
	kept := pl.chunks[:0]
	pl.trace.Chars = 0
	for _, c := range pl.chunks {
		parts, segs := c.parts[:0], c.segs[:0]
		for _, p := range c.parts {
			switch {
			case !covered[hex.EncodeToString(pl.keys[p.seg][:])]:
				parts = append(parts, p)
			case p.img != nil:
				pl.trace.Images--
			}
		}
		for _, s := range c.segs {
			if !covered[hex.EncodeToString(pl.keys[s][:])] {
				segs = append(segs, s)
			}
		}
		if c.parts, c.segs = parts, segs; len(parts) > 0 {
			c.finish()
			pl.trace.Chars += utf8.RuneCountInString(c.in.Text)
			kept = append(kept, c)
		}
	}
	pl.chunks, pl.trace.Chunks = kept, len(kept)
	return len(kept) > 0
}

// sendsImage reports whether makePlan keeps the cached text of r beside an
// image: the flow is mixed, and an image that is not cached is put into a
// chunk and sent - it is within the limits (the first of them always is, with
// input_max_images above 0), and an auditor takes its kind (lim.urlImages).
func (r *request) sendsImage(lim planLimits, cached func([32]byte) bool) bool {
	if !lim.mixed || lim.maxImages <= 0 {
		return false
	}
	for i := range r.segs {
		if s := &r.segs[i]; s.img != nil && len(s.img.Data) <= maxImageBase64 && (s.img.URL == "" || lim.urlImages) && !cached(s.key) {
			return true
		}
	}
	return false
}

// spread picks k of n indexes: the first, the last and evenly spaced ones in
// between (k < n). One chunk is the newest.
func spread(n, k int) []int {
	if k <= 1 {
		return []int{n - 1}
	}
	out := make([]int, 0, k)
	for i := 0; i < k; i++ {
		idx := (i*(n-1) + (k-1)/2) / (k - 1)
		if len(out) > 0 && idx <= out[len(out)-1] {
			idx = out[len(out)-1] + 1
		}
		out = append(out, idx)
	}
	return out
}
