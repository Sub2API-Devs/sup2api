package subhubclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"time"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"
)

// KVAccountIssueNamespace is the default namespace of AccountIssueStore.
const KVAccountIssueNamespace = "account_issue"

const (
	// issueMemoTTL is the longest an issue saved or cleared on another node
	// goes unseen here.
	issueMemoTTL         = 5 * time.Second
	maxIssueMessageBytes = 1000
	maxIssueURLBytes     = 4096
	accountStatusActive  = "active"
)

// AccountIssue is a block of an account somebody has to act on: a ban
// (CodeAccountBanned), a verification (CodeVerificationRequired) or a proxy the
// hub does not take (CodeProxySyncRejected).
type AccountIssue struct {
	Code           string `json:"code"`
	Message        string `json:"message,omitempty"`
	VerifyURL      string `json:"verify_url,omitempty"`
	AppealURL      string `json:"appeal_url,omitempty"`
	DetectedAtUnix int64  `json:"detected_at_unix,omitempty"`
}

// AccountIssueStore keeps the current issue of each account in Host.KV, for
// the badge and the dialog in the console.
type AccountIssueStore struct {
	host HostFunc
	ns   string
	now  func() time.Time
	memo *memo[int64, AccountIssue] // the zero issue: none
}

// NewAccountIssueStore returns a store in namespace (KVAccountIssueNamespace
// when empty).
func NewAccountIssueStore(host HostFunc, namespace string) *AccountIssueStore {
	if namespace == "" {
		namespace = KVAccountIssueNamespace
	}
	return &AccountIssueStore{host: host, ns: namespace, now: time.Now, memo: newMemo[int64, AccountIssue](memoMaxEntries)}
}

func accountKVKey(id int64) string { return strconv.FormatInt(id, 10) }

// SaveIssue replaces the account's issue. The links are opened from the
// console, so one that is not an http(s) URL is left out.
func (s *AccountIssueStore) SaveIssue(ctx context.Context, accountID int64, issue AccountIssue) error {
	if accountID <= 0 || issue.Code == "" {
		return errors.New("subhubclient: an account issue needs an account and a code")
	}
	now := s.now()
	issue.Message = textutil.Clip(issue.Message, maxIssueMessageBytes)
	issue.VerifyURL, issue.AppealURL = webURL(issue.VerifyURL), webURL(issue.AppealURL)
	if issue.DetectedAtUnix <= 0 {
		issue.DetectedAtUnix = now.Unix()
	}
	s.memo.set(accountID, issue, now.Add(issueMemoTTL), now)
	kv, err := s.host.kv()
	if err != nil {
		return err
	}
	raw, err := json.Marshal(issue)
	if err != nil {
		return err
	}
	if err := kv.Set(ctx, s.ns, accountKVKey(accountID), raw, issueTTL(issue.Code)); err != nil {
		return err
	}
	// Again, for a read that found the KV as it was before.
	s.memo.set(accountID, issue, now.Add(issueMemoTTL), now)
	return nil
}

// SaveUpstreamIssue is SaveIssue for a ban or a verification. It does not take
// the place of a proxy the hub refused: that holds the account's requests back.
func (s *AccountIssueStore) SaveUpstreamIssue(ctx context.Context, accountID int64, issue AccountIssue) error {
	if _, refused := s.ProxyRejected(ctx, []int64{accountID})[accountID]; refused {
		return nil
	}
	return s.SaveIssue(ctx, accountID, issue)
}

// issueTTL is how long the account stays disabled for the issue: a record
// nobody cleared does not outlive the block it explains. A refused proxy is
// itself what holds the requests back, so it lasts as long as a ban: were it to
// run out first, the account would send through its old proxy or none.
func issueTTL(code string) time.Duration {
	if code == CodeAccountBanned || code == CodeProxySyncRejected {
		return banDisable
	}
	return credentialDisable
}

func webURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxIssueURLBytes || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
		return ""
	}
	return raw
}

// GetIssue returns the account's issue, false when it has none.
func (s *AccountIssueStore) GetIssue(ctx context.Context, accountID int64) (AccountIssue, bool, error) {
	issues, err := s.GetIssuesMany(ctx, []int64{accountID})
	issue, ok := issues[accountID]
	return issue, ok, err
}

// GetIssuesMany returns the issues of those of accountIDs that have one, in one
// batch. It always asks the KV: the console has to see what another node has
// just found. With an error it returns what this process knows.
func (s *AccountIssueStore) GetIssuesMany(ctx context.Context, accountIDs []int64) (map[int64]AccountIssue, error) {
	out := map[int64]AccountIssue{}
	err := s.read(ctx, accountIDs, out)
	if err != nil {
		s.known(accountIDs, out)
	}
	return out, err
}

// known adds the issues this process remembers to out and returns the accounts
// it knows nothing of.
func (s *AccountIssueStore) known(accountIDs []int64, out map[int64]AccountIssue) (missing []int64) {
	now := s.now()
	for _, id := range accountIDs {
		issue, _, ok := s.memo.get(id, now)
		switch {
		case !ok:
			missing = append(missing, id)
		case issue.Code != "":
			out[id] = issue
		}
	}
	return missing
}

// read adds the issues the KV has of accountIDs to out.
func (s *AccountIssueStore) read(ctx context.Context, accountIDs []int64, out map[int64]AccountIssue) error {
	now := s.now()
	var ids []int64
	var keys []string
	var epochs []uint64
	for _, id := range accountIDs {
		if id > 0 {
			_, epoch, _ := s.memo.get(id, now)
			ids, keys, epochs = append(ids, id), append(keys, accountKVKey(id)), append(epochs, epoch)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	kv, err := s.host.kv()
	if err != nil {
		return err
	}
	values, err := getMany(ctx, kv, s.ns, keys)
	if err != nil {
		return err
	}
	for i, id := range ids {
		var issue AccountIssue
		if values[i].Found && json.Unmarshal(values[i].Value, &issue) == nil && issue.Code != "" {
			out[id] = issue
		}
		s.memo.observe(id, out[id], epochs[i], now.Add(issueMemoTTL), now)
	}
	return nil
}

// ProxyRejected returns the issues of those of accountIDs whose proxy the hub
// refused. The hub still has another one for them, or none, and would send
// their traffic out through it: until a proxy was accepted, nothing may be
// sent for them. It is asked before every request, so it goes by what this
// process read in the last seconds and waits only shortly for the KV; while
// that cannot be read, what was read last goes on.
func (s *AccountIssueStore) ProxyRejected(ctx context.Context, accountIDs []int64) map[int64]AccountIssue {
	issues := map[int64]AccountIssue{}
	if missing := s.known(accountIDs, issues); len(missing) > 0 {
		read, cancel := context.WithTimeout(ctx, gateReadTimeout)
		err := s.read(read, missing, issues)
		cancel()
		if err != nil && ctx.Err() == nil {
			s.host.warn(ctx, "read the account issues", "accounts", len(missing), "error", err.Error())
			s.keepLast(missing, issues)
		}
	}
	for id, issue := range issues {
		if issue.Code != CodeProxySyncRejected {
			delete(issues, id)
		}
	}
	return issues
}

// keepLast goes on with what was read last, for a moment.
func (s *AccountIssueStore) keepLast(accountIDs []int64, out map[int64]AccountIssue) {
	now := s.now()
	for _, id := range accountIDs {
		_, epoch, known := s.memo.get(id, now)
		if known || id <= 0 {
			continue
		}
		last := s.memo.last(id)
		s.memo.observe(id, last, epoch, now.Add(gateNegativeTTL), now)
		if last.Code != "" {
			out[id] = last
		}
	}
}

// DeleteUpstreamIssue is DeleteIssue for an account that was authorized anew:
// a proxy the hub refused is not settled by that.
func (s *AccountIssueStore) DeleteUpstreamIssue(ctx context.Context, accountID int64) error {
	issue, _, err := s.GetIssue(ctx, accountID)
	if err != nil || issue.Code == CodeProxySyncRejected {
		return err
	}
	return s.DeleteIssue(ctx, accountID)
}

// DeleteIssue forgets the account's issue, e.g. when the account is deleted.
func (s *AccountIssueStore) DeleteIssue(ctx context.Context, accountID int64) error {
	kv, err := s.host.kv()
	if err == nil {
		err = kv.Delete(ctx, s.ns, accountKVKey(accountID))
	}
	// After the KV: see memo.
	s.memo.delete(accountID)
	return err
}

// ClearIssueAndRestore puts an account back into scheduling once its owner has
// acted and forgets the issue. Only an automatic disable or cooldown whose
// reason starts with clearReasonPrefix is lifted (e.g.
// ReasonVerificationRequired; "" lifts any): the answer says what the
// account's status is now. The issue stays unless that is active, e.g. when
// the account is disabled for another reason or by an administrator, so that
// it can be tried again; so does one about the proxy, which only a proxy the
// hub accepts settles (Syncer).
func (s *AccountIssueStore) ClearIssueAndRestore(ctx context.Context, accountID int64, clearReasonPrefix string) (*pluginv1.SetAccountAutomaticStateResponse, error) {
	resp, err := pluginsdk.SetAccountAutomaticState(ctx, s.host.host(), &pluginv1.SetAccountAutomaticStateRequest{
		AccountId: accountID,
		State: &pluginv1.AccountAutomaticState{
			Action:            pluginv1.AccountAutomaticState_ACTION_CLEAR,
			ClearReasonPrefix: clearReasonPrefix,
		},
	})
	if err != nil {
		return nil, err
	}
	if resp.GetStatus() != accountStatusActive {
		return resp, nil
	}
	return resp, s.DeleteUpstreamIssue(ctx, accountID)
}
