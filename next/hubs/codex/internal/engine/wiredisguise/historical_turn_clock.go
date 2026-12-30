package wiredisguise

import "strconv"

// historicalTurnClock gives the deterministic timestamps of a thread's user turns. A turn's time is the sum of the
// gaps of every window and turn before it; the clock keeps the running sum, so all turns of one request, asked for in
// order, hash each gap once.
type historicalTurnClock struct {
	salt, threadID string
	thrTs, nowMs   int64
	ts             int64 // of turn next, before clamping
	next           int
}

func newHistoricalTurnClock(salt, threadID string, thrTs int64, winNum int, nowMs int64) *historicalTurnClock {
	ctxDelta, turnDelta, _ := deterministicCtxAndTurnDeltas(salt, "thr:"+threadID)
	ts := thrTs + ctxDelta + turnDelta
	for w := range winNum {
		ts += deterministicHistoricalGapMs(salt, threadID+":win:"+strconv.Itoa(w))
	}
	return &historicalTurnClock{salt: salt, threadID: threadID, thrTs: thrTs, nowMs: nowMs, ts: ts}
}

// at returns the timestamp of user turn turnIdx, which must not be below that of an earlier call.
func (c *historicalTurnClock) at(turnIdx int) int64 {
	for ; c.next < turnIdx; c.next++ {
		c.ts += deterministicHistoricalGapMs(c.salt, c.threadID+":step:"+strconv.Itoa(c.next))
	}
	if c.nowMs >= minPlausibleUUIDv7Ms && c.ts > c.nowMs {
		return max(c.thrTs, c.nowMs)
	}
	return c.ts
}

func historicalTurnTimestampMs(salt, threadID string, thrTs int64, winNum, turnIdx int, nowMs int64) int64 {
	return newHistoricalTurnClock(salt, threadID, thrTs, winNum, nowMs).at(turnIdx)
}

// newStatelessTurnClock returns the clock of the request's logical thread, or nil when its user turns take
// StatelessTurnTs: the client gave a start time, or the thread ID carries none.
func newStatelessTurnClock(ids TurnIdentity) *historicalTurnClock {
	if ids.HasClientTurnStartMs {
		return nil
	}
	logicalThr := logicalThreadID(ids)
	thrTs := uuidV7TimestampMs(logicalThr)
	if thrTs == 0 {
		return nil
	}
	return newHistoricalTurnClock(ids.Salt, logicalThr, thrTs, ids.WindowNumber, ids.NowMs)
}
