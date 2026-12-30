package wiredisguise

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tidwall/gjson"
)

// quadraticTurnTimestampMs is how the timestamps were computed up to 0.3.34: every turn from the thread's start.
func quadraticTurnTimestampMs(salt, threadID string, thrTs int64, winNum, turnIdx int, nowMs int64) int64 {
	ctxDelta, turnDelta, _ := deterministicCtxAndTurnDeltas(salt, "thr:"+threadID)
	ts := thrTs + ctxDelta + turnDelta
	for w := range winNum {
		ts += deterministicHistoricalGapMs(salt, threadID+":win:"+strconv.Itoa(w))
	}
	for u := range turnIdx {
		ts += deterministicHistoricalGapMs(salt, threadID+":step:"+strconv.Itoa(u))
	}
	if nowMs >= minPlausibleUUIDv7Ms && ts > nowMs {
		ts = max(thrTs, nowMs)
	}
	return ts
}

const clockThrTs int64 = 1_780_000_000_000

func clockIdentity(threadID string, winNum int, nowMs int64) TurnIdentity {
	var ids TurnIdentity
	ids.Salt, ids.ThreadID, ids.LogicalThreadID = "salt-a", threadID, threadID
	ids.UserID, ids.ApiKeyID = 7, 9
	ids.WindowNumber, ids.NowMs = winNum, nowMs
	ids.StatelessTurnTs = clockThrTs + 5
	ids.TurnID = SaltedEntityUUIDv7("salt-a", 9, "current", clockThrTs+100, nowMs)
	return ids
}

func userTurns(n int) ([]byte, []gjson.Result) {
	var b bytes.Buffer
	b.WriteByte('[')
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(`{"type":"message","role":"user","content":[{"type":"input_text","text":"q` + strconv.Itoa(i) +
			`"}]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"a"}]}`)
	}
	b.WriteByte(']')
	return b.Bytes(), gjson.ParseBytes(b.Bytes()).Array()
}

func TestHistoricalTurnClockMatchesQuadratic(t *testing.T) {
	const turns = 60
	// The last two reach the present in the middle of the history, and before its first turn.
	for _, nowMs := range []int64{0, clockThrTs + 365*86_400_000, clockThrTs + 200_000, clockThrTs - 1} {
		for _, winNum := range []int{0, 1, 5} {
			clock := newHistoricalTurnClock("s", "thr", clockThrTs, winNum, nowMs)
			skipping := newHistoricalTurnClock("s", "thr", clockThrTs, winNum, nowMs)
			for u := range turns {
				want := quadraticTurnTimestampMs("s", "thr", clockThrTs, winNum, u, nowMs)
				if got := clock.at(u); got != want {
					t.Fatalf("now=%d win=%d turn=%d: %d, want %d", nowMs, winNum, u, got, want)
				}
				if got := historicalTurnTimestampMs("s", "thr", clockThrTs, winNum, u, nowMs); got != want {
					t.Fatalf("single: now=%d win=%d turn=%d: %d, want %d", nowMs, winNum, u, got, want)
				}
				if u%7 == 3 && skipping.at(u) != want {
					t.Fatalf("skipping: now=%d win=%d turn=%d differs", nowMs, winNum, u)
				}
			}
		}
	}
}

// Every turn ID of a request is byte for byte what computing each turn on its own gives, with the turns known from
// the history left out and with every way a turn gets its time.
func TestPlannedTurnIDsMatchQuadratic(t *testing.T) {
	const turns = 40
	src, items := userTurns(turns)
	thread := SaltedEntityUUIDv7("salt-a", 9, "thread", clockThrTs, clockThrTs+1)
	noTime := "7b0c1a52-3f53-4b1c-9d5e-0a1b2c3d4e5f" // a UUIDv4
	for name, change := range map[string]func(*TurnIdentity){
		"plain":        func(*TurnIdentity) {},
		"clamped":      func(ids *TurnIdentity) { ids.NowMs = clockThrTs + 90_000 },
		"history":      func(ids *TurnIdentity) { ids.TurnHistory = []string{"t0", "", "t2"} },
		"client start": func(ids *TurnIdentity) { ids.HasClientTurnStartMs = true },
		"no time":      func(ids *TurnIdentity) { ids.ThreadID, ids.LogicalThreadID = noTime, noTime },
	} {
		ids := clockIdentity(thread, 2, clockThrTs+86_400_000)
		change(&ids)
		_, got := planInputTurnIDsFromItems(src, items, ids, false)
		for k := range turns - 1 {
			want := ""
			if k < len(ids.TurnHistory) {
				want = ids.TurnHistory[k]
			}
			if want == "" {
				want = quadraticTurnID(ids, k, src, items[2*k])
			}
			if got[2*k] != want || got[2*k+1] != want {
				t.Fatalf("%s: turn %d = %q, want %q", name, k, got[2*k], want)
			}
		}
		if got[2*turns-2] != ids.TurnID {
			t.Fatalf("%s: the current turn = %q", name, got[2*turns-2])
		}
	}
}

func quadraticTurnID(ids TurnIdentity, k int, src []byte, item gjson.Result) string {
	ts := ids.StatelessTurnTs
	if thrTs := uuidV7TimestampMs(ids.LogicalThreadID); thrTs > 0 && !ids.HasClientTurnStartMs {
		ts = quadraticTurnTimestampMs(ids.Salt, ids.LogicalThreadID, thrTs, ids.WindowNumber, k, ids.NowMs)
	}
	raw := "turn:" + ids.LogicalThreadID + ":uturn:" + strconv.Itoa(k) + ":" + userTurnItemDigest(src, item)
	return clampItemUUIDv7ToThread(SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, raw, ts, ids.NowMs), ids)
}

// 20000 turns take 2*10^8 hashes when every turn starts over, tens of seconds; once per gap it is well under one.
func TestPlannedTurnIDsAreLinear(t *testing.T) {
	src, items := userTurns(20_000)
	ids := clockIdentity(SaltedEntityUUIDv7("salt-a", 9, "thread", clockThrTs, clockThrTs+1), 0, 0)
	begun := time.Now()
	_, got := planInputTurnIDsFromItems(src, items, ids, false)
	if took := time.Since(begun); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
	if strings.TrimSpace(got[len(got)-3]) == "" {
		t.Fatal("no turn ID")
	}
}
