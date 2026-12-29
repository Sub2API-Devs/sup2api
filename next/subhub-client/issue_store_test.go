package subhubclient

import (
	"errors"
	"testing"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

func TestAccountIssueStore(t *testing.T) {
	h := newFakeHost()
	s := NewAccountIssueStore(h.fn(), "")
	ban := AccountIssue{Code: CodeAccountBanned, Message: "tos", AppealURL: "https://a.test/", DetectedAtUnix: 5}
	verify := AccountIssue{Code: CodeVerificationRequired, VerifyURL: "https://v.test/", DetectedAtUnix: 6}
	unsafe := verify
	unsafe.AppealURL = "javascript:alert(1)"
	for id, issue := range map[int64]AccountIssue{1: ban, 2: unsafe, 9: {Code: CodeProxySyncRejected}} {
		if err := s.SaveIssue(t.Context(), id, issue); err != nil {
			t.Fatal(err)
		}
		// The record ends with the disable it explains; a refused proxy lasts as long as a ban.
		want := map[string]time.Duration{CodeAccountBanned: 365 * day, CodeVerificationRequired: 30 * day, CodeProxySyncRejected: 365 * day}[issue.Code]
		if got := h.kv.ttls[KVAccountIssueNamespace+"\x00"+accountKVKey(id)]; got != want {
			t.Errorf("%s is kept %v, want %v", issue.Code, got, want)
		}
	}
	if s.SaveIssue(t.Context(), 0, ban) == nil || s.SaveIssue(t.Context(), 1, AccountIssue{}) == nil {
		t.Error("saved an issue without an account or a code")
	}
	other := NewAccountIssueStore(h.fn(), "")
	reads := h.kv.count("Get")
	for range 2 {
		got, err := other.GetIssuesMany(t.Context(), []int64{1, 2, 3, 0})
		if err != nil || len(got) != 2 || got[1] != ban || got[2] != verify {
			t.Fatalf("GetIssuesMany = %+v, %v", got, err)
		}
	}
	if n := h.kv.count("Get") - reads; n != 2 {
		t.Errorf("%d reads, want one batch each", n)
	}

	// Disabled for another reason, or by an administrator: nothing is over yet.
	for _, h.status = range []string{"auto_disabled", "disabled"} {
		resp, err := s.ClearIssueAndRestore(t.Context(), 2, ReasonVerificationRequired)
		if err != nil || resp.GetStatus() != h.status {
			t.Fatalf("ClearIssueAndRestore = %v, %v", resp, err)
		}
		if _, found, err := NewAccountIssueStore(h.fn(), "").GetIssue(t.Context(), 2); !found || err != nil {
			t.Errorf("%s: the issue is gone (%v)", h.status, err)
		}
	}
	h.status, h.states = "", nil
	resp, err := s.ClearIssueAndRestore(t.Context(), 2, ReasonVerificationRequired)
	if err != nil || resp.GetStatus() != "active" || len(h.states) != 1 {
		t.Fatalf("ClearIssueAndRestore = %v, %v", resp, err)
	}
	st := h.states[0]
	if st.GetAccountId() != 2 || st.GetState().GetAction() != pluginv1.AccountAutomaticState_ACTION_CLEAR ||
		st.GetState().GetClearReasonPrefix() != ReasonVerificationRequired || st.GetState().GetRelease() != nil {
		t.Errorf("state %v", st)
	}
	if _, found, err := s.GetIssue(t.Context(), 2); found || err != nil {
		t.Errorf("the issue is still there (%v)", err)
	}

	// An account that could not be restored keeps its issue.
	h.stateErr = errors.New("core down")
	if _, err := s.ClearIssueAndRestore(t.Context(), 1, ""); err == nil {
		t.Error("no error")
	}
	if _, found, _ := s.GetIssue(t.Context(), 1); !found {
		t.Error("the issue is gone")
	}
}

// The prefix lifts what the classifier disables with.
func TestIssueReasonsStartTheDisable(t *testing.T) {
	c := &Classifier{Identity: newID}
	for code, prefix := range map[string]string{CodeAccountBanned: ReasonAccountBanned, CodeVerificationRequired: ReasonVerificationRequired} {
		r := c.Classify(t.Context(), classifyRequest(403, errorBody(code, "m"), nil), testNow).GetAutomaticState().GetReason()
		if len(r) <= len(prefix) || r[:len(prefix)] != prefix {
			t.Errorf("%s: reason %q", code, r)
		}
	}
}

// What another node has just found shows at once in the console, though the
// requests here go by what was read a moment ago.
func TestAccountIssueOfAnotherNode(t *testing.T) {
	h := newFakeHost()
	here, other := NewAccountIssueStore(h.fn(), ""), NewAccountIssueStore(h.fn(), "")
	reads := h.kv.count("Get")
	for range 3 {
		if got := here.ProxyRejected(t.Context(), []int64{1}); len(got) != 0 {
			t.Fatalf("refused %v", got)
		}
	}
	if n := h.kv.count("Get") - reads; n != 1 {
		t.Errorf("%d reads for three requests, want 1", n)
	}
	if err := other.SaveIssue(t.Context(), 1, AccountIssue{Code: CodeProxySyncRejected}); err != nil {
		t.Fatal(err)
	}
	if issue, _, _ := here.GetIssue(t.Context(), 1); issue.Code != CodeProxySyncRejected {
		t.Errorf("issue %+v", issue)
	}
	if got := here.ProxyRejected(t.Context(), []int64{1}); len(got) != 1 {
		t.Error("the requests do not go by what the console just read")
	}
}
