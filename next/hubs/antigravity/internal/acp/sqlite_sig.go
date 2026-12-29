package acp

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ReadTurnSignatureFromAccountDir reads the thought signature and upstream response id of the latest model step from
// <accountDir>/.gemini/antigravity-cli/conversations/<sessionID>.db in pure Go (zero CGO).
func ReadTurnSignatureFromAccountDir(accountDir, sessionID string) (thoughtSignature, responseID string) {
	return readTurnSignature(accountDir, sessionID, -1)
}

// readTurnSignature ignores the steps up to afterStep. agy may commit the last step just after it reports the end of
// the turn, so a miss is retried briefly.
func readTurnSignature(accountDir, sessionID string, afterStep int) (thoughtSignature, responseID string) {
	path := conversationDBPath(accountDir, sessionID)
	for _, delay := range []time.Duration{0, 30 * time.Millisecond, 80 * time.Millisecond} {
		time.Sleep(delay)
		if _, err := os.Stat(path); path == "" || err != nil {
			return "", ""
		}
		step := lastModelStep(path)
		if step.index > afterStep && (step.signature != "" || step.responseID != "") {
			return step.signature, step.responseID
		}
	}
	return "", ""
}

// lastConversationStep returns the position of the latest model step, -1 when there is none.
func lastConversationStep(accountDir, sessionID string) int {
	if path := conversationDBPath(accountDir, sessionID); path != "" {
		return lastModelStep(path).index
	}
	return -1
}

func conversationDBPath(accountDir, sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if accountDir == "" || !validResponseIDRE.MatchString(sid) {
		return ""
	}
	return filepath.Join(accountDir, ".gemini", "antigravity-cli", "conversations", sid+".db")
}

type modelStep struct {
	index      int
	signature  string
	responseID string
}

func lastModelStep(path string) modelStep {
	last := modelStep{index: -1}
	db := openSQLite(path)
	if db == nil {
		return scanModelStep(path)
	}
	db.eachRow(db.tableRoot("steps"), func(row sqliteRow) {
		for _, blob := range row.blobs {
			if sig, rid := ExtractThoughtSignatureFromStepPayload(blob); sig != "" || rid != "" {
				last = modelStep{index: int(row.rowID), signature: sig, responseID: rid}
			}
		}
	})
	return last
}

// scanModelStep handles a file that is not a SQLite database: a bare step payload, or payloads between other data.
func scanModelStep(path string) modelStep {
	raw, err := os.ReadFile(path)
	if err != nil {
		return modelStep{index: -1}
	}
	sig, rid := ExtractThoughtSignatureFromStepPayload(raw)
	if sig == "" && rid == "" {
		sig, rid = scanBinaryForField20Frames(raw)
	}
	if sig == "" && rid == "" {
		return modelStep{index: -1}
	}
	return modelStep{signature: sig, responseID: rid}
}

// scanBinaryForField20Frames looks for Protobuf field 20 with wire type 2 (0xa2 0x01). A hit counts only when its
// content parses as Protobuf to the last byte, which random data and frames cut by a page boundary do not.
func scanBinaryForField20Frames(raw []byte) (thoughtSignature, responseID string) {
	marker := []byte{0xa2, 0x01}
	for offset := 0; offset < len(raw); offset++ {
		idx := bytes.Index(raw[offset:], marker)
		if idx < 0 {
			break
		}
		offset += idx
		ln, next, ok := readVarint(raw, offset+len(marker))
		if !ok || ln == 0 || ln > uint64(len(raw)-next) {
			continue
		}
		frame := raw[next : next+int(ln)]
		if _, whole := parseProtobuf(frame); !whole {
			continue
		}
		sig, rid := parsePlannerResponseFields(frame)
		if sig != "" {
			thoughtSignature = sig
		}
		if rid != "" {
			responseID = rid
		}
	}
	return thoughtSignature, responseID
}
