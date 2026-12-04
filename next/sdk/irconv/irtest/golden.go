package irtest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	irv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
)

// UpdateEnv is the environment variable that, set to 1, makes the kit
// write its golden files instead of comparing with them.
const UpdateEnv = "IRTEST_UPDATE"

// Sample is a request or a reply in the protocol under test.
type Sample struct {
	Name string
	Body []byte
}

// Samples reads the files matching pattern as samples named after the
// files, without the extension.
func Samples(t testing.TB, pattern string) []Sample {
	t.Helper()
	files, err := filepath.Glob(pattern)
	if err != nil || len(files) == 0 {
		t.Fatalf("irtest: no sample matches %s (%v)", pattern, err)
	}
	var out []Sample
	for _, f := range files {
		body, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("irtest: %v", err)
		}
		name := filepath.Base(f)
		out = append(out, Sample{Name: name[:len(name)-len(filepath.Ext(name))], Body: body})
	}
	return out
}

// golden compares got with the file name of dir, or writes the file when
// UpdateEnv is set. An empty dir keeps no golden files.
func golden(t testing.TB, dir, name string, got []byte) {
	t.Helper()
	if dir == "" {
		return
	}
	path := filepath.Join(dir, name)
	if os.Getenv(UpdateEnv) == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("irtest: %v", err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("irtest: %v", err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("irtest: no golden file %s: run the test once with %s=1 and review what it writes", path, UpdateEnv)
	}
	if !bytes.Equal(want, got) {
		t.Errorf("%s differs from what the converter gives now (%s=1 rewrites it)\n--- golden\n%s\n--- now\n%s", path, UpdateEnv, want, got)
	}
}

// messagesJSON is messages as indented JSON, one way every time (protojson
// alone varies its spacing on purpose).
func messagesJSON[M proto.Message](t testing.TB, messages ...M) []byte {
	t.Helper()
	list := make([]json.RawMessage, len(messages))
	for i, m := range messages {
		b, err := protojson.Marshal(m)
		if err != nil {
			t.Fatalf("irtest: %v", err)
		}
		list[i] = b
	}
	var out bytes.Buffer
	raw, _ := json.Marshal(list)
	if len(list) == 1 {
		raw = list[0]
	}
	if err := json.Indent(&out, raw, "", "  "); err != nil {
		t.Fatalf("irtest: %v", err)
	}
	return append(out.Bytes(), '\n')
}

// indented is body as indented JSON, body itself when it is not JSON.
func indented(body []byte) []byte {
	var out bytes.Buffer
	if json.Indent(&out, body, "", "  ") != nil {
		return body
	}
	return append(out.Bytes(), '\n')
}

// checkLosses fails for a loss without a path or a note, and for one whose
// path is on the wrong side: a reply's losses start with "response.", a
// request's do not.
func checkLosses(t testing.TB, what string, losses []*irv1.Loss, reply bool) {
	t.Helper()
	for _, l := range losses {
		isReply := len(l.GetPath()) >= 9 && l.GetPath()[:9] == "response."
		switch {
		case l.GetPath() == "":
			t.Errorf("%s: a loss names no path: %v", what, l)
		case isReply != reply:
			t.Errorf("%s: loss path %q: the losses of a reply start with \"response.\", those of a request do not", what, l.GetPath())
		}
	}
}
