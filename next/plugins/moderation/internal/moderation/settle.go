package moderation

import (
	"encoding/hex"
	"slices"
)

// Between a run and the verdict cache: what a queued job leaves out because it
// has passed, and what the runs of a request store.

// allPassed reports whether every segment of the chunks is in passed.
func (m *moderation) allPassed(passed map[[32]byte]bool) bool {
	for _, ch := range m.chunks {
		for _, s := range ch.segs {
			if !passed[m.plan.keys[s]] {
				return false
			}
		}
	}
	return true
}

// leavePassed leaves the segments in passed out of the chunks of a queued job,
// by the rule of makePlan: in a mixed flow an image that has not passed keeps
// the text of its request. It reports whether a chunk is left.
func (m *moderation) leavePassed(passed map[[32]byte]bool) bool {
	images := m.imageKeys()
	keepText := m.snap.mixedImages(m.flow) && slices.ContainsFunc(images, func(key [32]byte) bool { return !passed[key] })
	skip := map[string]bool{}
	for _, ch := range m.chunks {
		for _, s := range ch.segs {
			key := m.plan.keys[s]
			if passed[key] && (!keepText || slices.Contains(images, key)) {
				skip[hex.EncodeToString(key[:])] = true
			}
		}
	}
	if len(skip) == 0 {
		return true
	}
	m.plan.trace.Cached += len(skip)
	left := m.plan.without(skip)
	m.setPlan(m.plan)
	return left
}

// imageKeys are the keys of the images the chunks send.
func (m *moderation) imageKeys() (keys [][32]byte) {
	for _, ch := range m.chunks {
		for _, part := range ch.parts {
			if part.img != nil {
				keys = append(keys, m.plan.keys[part.seg])
			}
		}
	}
	return keys
}

// settleVerdicts stores what the runs decided in the verdict cache, each
// chunk by its own run (runs[i] is chunk i; new-api gate.go settleBlocks):
// nothing for a run that errored, hit or pass - a hit may stand only
// because a later stage failed, so the content is moderated again; a hit is
// stored for the set of segments of the chunk, unless an auditor received a
// URL image with it (the content can change behind the same address); a pass
// (also an overturned one) counts for the chunk's segments unless a whole
// stage was skipped. A segment is stored as a pass when every chunk holding it
// passed. A URL image an auditor could have received is never stored as a
// pass, for the same reason; the segments beside it are.
//
// An image counts only when an auditor received it in a call that judged: one
// that was skipped - not redrawn in time, too large, undecodable, beyond the
// request budget, left out of a retry, unusable for the OpenAI auditor - is
// neither stored as a pass nor part of the hit set. For the set of a hit any
// judging auditor of the run will do (Trace.receivedImages); for a pass the
// image must have been received by an auditor that itself passed, in a stage
// that passed (Trace.passedImages) - not by one that hit while another
// auditor, which never got the image, passed the text. An image nobody
// received is moderated again with the next request that holds it, together
// with the text of that request, although that has passed (makePlan).
//
// A chunk whose run ends in a pass while it holds an image that some auditor
// received and no passing auditor did (Trace.judgedUnpassedImage: the first
// stage hit because of the image and a text-only reviewer overturned it, or
// one all / at_least stage whose passing auditors did not get the image)
// stores no pass for ANY of its segments, the text included (the owner's
// decision of 2026-11-10): the request is let through, like an audit that
// reached no conclusion, and it gets that result every time - the same
// request is not let through first and refused later.
//
// Two things make that hold. Nothing is stored here, so the request does not
// cache its own text. And in a mixed flow (some auditors take images, some do
// not: snapshot.mixedImages) the plan keeps the text of a request beside an
// image that is not cached, also text that some OTHER request cached as
// passed (makePlan, fifth round): were it left out, the image would be alone
// in its chunk, the auditor that got it would hit again, the reviewer would
// have nothing to judge and be skipped, and the request that was let through
// would be refused, counted as a violation and replayed as a hit from then
// on. So the result of a request does not depend on what other requests
// cached. The cost: these requests are never answered from the cache, every
// one of them calls the auditors again, and a request with an image that is
// not cached sends its text again although it is cached. (new-api refuses
// them: there an image is a block of its own, which a text-only auditor
// cannot overturn.) A flow whose auditors all take images does not keep the
// text: its reviewer gets the image too, and the case that is left there is
// described at makePlan.
//
// The exception that stays: a request that holds ONLY the image. No reviewer
// has anything to judge there, the hit of the auditor that got the image
// stands, and {image} is cached as a hit. From then on every request that
// holds the image is refused by replay, also one that was let through
// before. That hit was established by a different request.
//
// It is called once per run (the shared pre run, the post worker), not per
// request. It decides what is stored and hands it over (storeVerdicts),
// under the clear counter of now (scopeNow) and with the reading of the
// request's lookup (m.asked): the write runs in the background, and leaves
// alone what a review changed since the request asked the cache (writeRun).
func (p *Plugin) settleVerdicts(m *moderation, runs []Trace) {
	if m.plan == nil || m.cfg.cacheTTL <= 0 {
		return
	}
	passed := map[int]int{}
	var hits []storedHit
	at := p.now().Unix()
	for i := range min(len(runs), len(m.chunks)) {
		run, ch := &runs[i], m.chunks[i]
		switch {
		case run.Errored:
		case run.Final == Hit:
			if keys := m.hitKeys(ch, run); len(keys) > 0 {
				hits = append(hits, newStoredHit(m.rec.RequestID, hexKeys(keys), *run, at))
			}
		case run.judgedUnpassedImage():
			// Nothing is stored: judged as a whole again the next time.
		case !run.stageSkipped():
			countPassed(passed, ch, run)
		}
	}
	var passes [][32]byte
	for s, key := range m.plan.keys {
		if n := passed[s]; n > 0 && n == m.plan.pieces[s] {
			passes = append(passes, key)
		}
	}
	p.storeVerdicts(p.scopeNow(m.flow), passes, hits, at, m.cfg.cacheTTL, m.asked)
}

// countPassed counts the segments of ch, whose run passed, in passed: all but
// the images the pass says nothing about (unreceived).
func countPassed(passed map[int]int, ch *chunk, run *Trace) {
	skipped := unreceived(ch, run.passedImages)
	for _, s := range ch.segs {
		if !skipped[s] {
			passed[s]++
		}
	}
}

// unreceived are the request segments of the images of ch that are not among
// received(), the images of its run that count (Trace.receivedImages for a
// hit, Trace.passedImages for a pass): nothing was decided about them. A URL
// image always is one of them: what was decided about it does not last. The
// images of a chunk are its image parts, in order. The images a flow without
// an image auditor dropped (dropImages) are no parts and not among them: such
// a flow has nothing to say about an image, and they pass with their chunk
// (admit).
func unreceived(ch *chunk, received func() map[int]bool) map[int]bool {
	var out map[int]bool
	var got map[int]bool
	image := 0
	for _, part := range ch.parts {
		if part.img == nil {
			continue
		}
		if got == nil {
			got, out = received(), map[int]bool{}
		}
		if !got[image] || part.img.URL != "" {
			out[part.seg] = true
		}
		image++
	}
	return out
}

// receivedURLImage reports whether an auditor of run, the run of ch, received
// a URL image in a call that judged.
func receivedURLImage(ch *chunk, run *Trace) bool {
	if !ch.in.HasURLImage {
		return false
	}
	for i := range run.receivedImages() {
		if i < len(ch.in.Images) && ch.in.Images[i].URL != "" {
			return true
		}
	}
	return false
}

// hitKeys is the hit set of a chunk whose run hit (sentKeys): nothing when an
// auditor received a URL image with it.
func (m *moderation) hitKeys(ch *chunk, run *Trace) [][32]byte {
	if receivedURLImage(ch, run) {
		return nil
	}
	return m.sentKeys(ch, run)
}

// sentKeys are the hashes of the segments of a chunk the auditors of run,
// its run, judged, in request order: the segments with a part in it, without
// the images no auditor received (unreceived). The images a flow without an
// image auditor dropped (dropImages) are not among them either, so the hit
// set of the chunk is what was judged and nothing else.
func (m *moderation) sentKeys(ch *chunk, run *Trace) [][32]byte {
	skipped := unreceived(ch, run.receivedImages)
	var keys [][32]byte
	last := -1
	for _, part := range ch.parts {
		if part.seg != last && !skipped[part.seg] {
			keys = append(keys, m.plan.keys[part.seg])
			last = part.seg
		}
	}
	return keys
}
