package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/hubs/antigravity/internal/acp/agytest"
)

func pbBytes(field uint64, val []byte) []byte {
	out := binary.AppendUvarint(nil, field<<3|2)
	out = binary.AppendUvarint(out, uint64(len(val)))
	return append(out, val...)
}

func stepPayload(sig []byte, respID string, text int) []byte {
	inner := pbBytes(1, bytes.Repeat([]byte("t"), text))
	inner = append(inner, pbBytes(6, []byte(respID))...)
	inner = append(inner, pbBytes(14, sig)...)
	return append(pbBytes(3, []byte("header")), pbBytes(20, inner)...)
}

// writeConversation creates a real database through Python's sqlite3. Without checkpoint the process exits hard, so
// that the rows exist only in the write-ahead log.
func writeConversation(t *testing.T, dir, sid string, pageSize string, checkpoint bool, payloads ...[]byte) string {
	t.Helper()
	path := conversationDBPath(dir, sid)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const script = `
import os, sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("PRAGMA page_size=" + sys.argv[2])
db.execute("PRAGMA journal_mode=WAL")
db.execute("CREATE TABLE other (x BLOB)")
db.execute("CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, note TEXT, step_payload BLOB, extra BLOB)")
for i, p in enumerate(sys.stdin.read().split()):
    db.execute("INSERT INTO steps VALUES (?, 14, 'user input', zeroblob(50), NULL)", (2 * i,))
    db.execute("INSERT INTO steps VALUES (?, 15, 'model', ?, x'00')", (2 * i + 1, bytes.fromhex(p)))
    db.commit()
if sys.argv[3] == "1":
    db.execute("PRAGMA wal_checkpoint(TRUNCATE)")
os._exit(0)
`
	hexPayloads := make([]string, 0, len(payloads))
	for _, p := range payloads {
		hexPayloads = append(hexPayloads, hex.EncodeToString(p))
	}
	cmd := agytest.PythonCommand(t, "-c", script, path, pageSize, map[bool]string{true: "1", false: "0"}[checkpoint])
	cmd.Stdin = strings.NewReader(strings.Join(hexPayloads, "\n"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("python3: %v\n%s", err, out)
	}
	return path
}

func TestSignatureFromSQLite(t *testing.T) {
	small, large := []byte("0123456789abcdef-small"), make([]byte, 20_000)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range large {
		large[i] = byte(rng.Uint32())
	}
	copy(large[9000:], []byte{0xa2, 0x01, 0x05}) // looks like another field 20 inside the signature
	for _, pageSize := range []string{"512", "4096", "65536"} {
		for _, checkpoint := range []bool{false, true} {
			dir := t.TempDir()
			var payloads [][]byte
			for range 30 { // enough rows for interior pages
				payloads = append(payloads, stepPayload(small, "resp_earlier_1", 700))
			}
			payloads = append(payloads, stepPayload(large, "resp_final_22", 9000))
			path := writeConversation(t, dir, "sess_sqlite_1", pageSize, checkpoint, payloads...)
			wal, _ := os.Stat(path + "-wal")
			if checkpoint == (wal != nil && wal.Size() > 0) {
				t.Fatalf("test setup: checkpoint=%v but wal=%v", checkpoint, wal)
			}
			sig, rid := ReadTurnSignatureFromAccountDir(dir, "sess_sqlite_1")
			if rid != "resp_final_22" || sig != base64.StdEncoding.EncodeToString(large) {
				t.Errorf("page %s checkpoint=%v: id %q, signature of %d chars", pageSize, checkpoint, rid, len(sig))
			}
			if last := lastConversationStep(dir, "sess_sqlite_1"); last != 61 {
				t.Errorf("last step %d, want 61", last)
			} else if sig, rid := readTurnSignature(dir, "sess_sqlite_1", last); sig != "" || rid != "" {
				t.Error("a step from before this answer was used")
			}
		}
	}
}

// A database that is damaged or cut off may lose rows but must neither crash nor hang.
func TestDamagedSQLiteIsHarmless(t *testing.T) {
	dir := t.TempDir()
	path := writeConversation(t, dir, "sess_sqlite_2", "512", true, stepPayload([]byte("0123456789abcdef"), "resp_12345678", 3000))
	good, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(3, 4))
	for range 3000 {
		bad := bytes.Clone(good[:rng.IntN(len(good)+1)])
		for i := 0; i < 8 && len(bad) > 0; i++ {
			bad[rng.IntN(len(bad))] = byte(rng.Uint32())
		}
		if err := os.WriteFile(path, bad, 0o600); err != nil {
			t.Fatal(err)
		}
		lastModelStep(path)
	}
}

func TestRawScanRejectsAccidentalMarkers(t *testing.T) {
	junk := append([]byte("noise"), 0xa2, 0x01, 0x20)
	junk = append(junk, bytes.Repeat([]byte{0x72, 0x18}, 40)...) // field 14 with a length beyond the frame
	if sig, rid := scanBinaryForField20Frames(junk); sig != "" || rid != "" {
		t.Fatalf("accidental match: %q %q", sig, rid)
	}
	want := []byte("0123456789abcdef")
	if sig, _ := scanBinaryForField20Frames(append(junk, stepPayload(want, "resp_12345678", 5)...)); sig != base64.StdEncoding.EncodeToString(want) {
		t.Fatalf("real frame was missed: %q", sig)
	}
}
