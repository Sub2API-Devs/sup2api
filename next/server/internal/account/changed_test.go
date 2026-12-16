package account

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// account:changed drops only what the change makes outdated when it names
// the account and its groups, and keeps the older behaviour (drop more)
// for messages of older cores, so new and old nodes can run side by side
// during a rolling update.
func TestAccountChangedDropsByID(t *testing.T) {
	s := New(Deps{})
	seed := func() {
		s.groups.Put(1, groupSnap{refs: []core.AccountRef{{ID: 10}, {ID: 11}}}) // holds 10
		s.groups.Put(2, groupSnap{refs: []core.AccountRef{{ID: 11}}})           // 10 joins it
		s.groups.Put(3, groupSnap{refs: []core.AccountRef{{ID: 12}}})           // unrelated
		for _, id := range []int64{10, 11, 12} {
			s.accounts.Put(id, &core.Account{AccountRef: core.AccountRef{ID: id}})
		}
	}
	groups := func() (out []int64) {
		for _, id := range []int64{1, 2, 3} {
			if _, ok := s.groups.Peek(id); ok {
				out = append(out, id)
			}
		}
		return out
	}
	accounts := func() (out []int64) {
		for _, id := range []int64{10, 11, 12} {
			if _, ok := s.accounts.Peek(id); ok {
				out = append(out, id)
			}
		}
		return out
	}

	// New format: account 10, now in group 2 (it left group 1).
	seed()
	s.onAccountChanged([]byte(`{"account_id":10,"group_ids":[2]}`))
	require.Equal(t, []int64{3}, groups(), "its groups before and after the change")
	require.Equal(t, []int64{11, 12}, accounts(), "only its own details")

	// No groups after the change (deleted): the groups that held it.
	seed()
	s.onAccountChanged([]byte(`{"account_id":10,"group_ids":[]}`))
	require.Equal(t, []int64{2, 3}, groups())
	require.Equal(t, []int64{11, 12}, accounts())

	// An older core's message names the account only: every group.
	seed()
	s.onAccountChanged([]byte(`{"account_id":10}`))
	require.Empty(t, groups())
	require.Equal(t, []int64{11, 12}, accounts())

	// Without an account id (bulk change, group deleted, unreadable): all.
	for _, payload := range []string{`{}`, `{"reason":"group_deleted"}`, `{"reason":"plugin_purged","plugin_key":"p","count":2}`, `not json`} {
		seed()
		s.onAccountChanged([]byte(payload))
		require.Empty(t, groups(), payload)
		require.Empty(t, accounts(), payload)
	}

	// A quota write keeps the directory.
	seed()
	s.onAccountChanged([]byte(`{"account_id":10,"kind":"quota"}`))
	require.Equal(t, []int64{1, 2, 3}, groups())
	require.Equal(t, []int64{10, 11, 12}, accounts())
}

func TestAccountChangePayload(t *testing.T) {
	bus := &fakeBus{}
	var got []byte
	bus.Subscribe(core.ChannelAccountChanged, func(p []byte) { got = p })
	require.NoError(t, core.PublishAccountChange(t.Context(), bus, core.AccountChange{AccountID: 4, GroupIDs: []int64{}}))
	require.JSONEq(t, `{"account_id":4,"group_ids":[]}`, string(got))
	require.Equal(t, core.AccountChange{AccountID: 4, GroupIDs: []int64{}}, core.ParseAccountChange(got))
	require.NoError(t, core.PublishAccountChange(t.Context(), bus, core.AccountChange{AccountID: 4}))
	require.JSONEq(t, `{"account_id":4,"group_ids":null}`, string(got))
	require.Nil(t, core.ParseAccountChange(got).GroupIDs, "groups not known")
}
