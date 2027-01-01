package clientsim

import "testing"

func TestConversationNamesLeaves(t *testing.T) {
	type names = conversationNames
	for name, tc := range map[string]struct {
		frame, held names
		want        bool
	}{
		"nothing named":                        {names{}, names{thread: "T"}, false},
		"first names on an unnamed handshake":  {names{thread: "T", cacheKey: "K"}, names{}, false},
		"the thread decides over the key":      {names{thread: "T", cacheKey: "K2"}, names{thread: "t", cacheKey: "K"}, false},
		"another thread of the same session":   {names{thread: "T2", session: "S"}, names{thread: "T", session: "S"}, true},
		"another session":                      {names{session: "S2"}, names{session: "S", cacheKey: "K"}, true},
		"another cache key":                    {names{cacheKey: "K2"}, names{cacheKey: "K"}, true},
		"another conversation ID":              {names{conversation: "C2"}, names{conversation: "C"}, true},
		"a cache key beside a session":         {names{cacheKey: "K"}, names{session: "S"}, false},
		"the thread is the known cache key":    {names{thread: "K"}, names{cacheKey: "K"}, false},
		"a thread unlike the known cache key":  {names{thread: "T"}, names{cacheKey: "K"}, true},
		"a child of the thread":                {names{thread: "T", parentThread: "T"}, names{thread: "T"}, true},
		"a subagent":                           {names{subagent: "review"}, names{thread: "T"}, true},
		"the connection of a subagent":         {names{parentThread: "P", subagent: "review"}, names{parentThread: "P", subagent: "review"}, false},
		"a subagent's frame without its names": {names{}, names{parentThread: "P", subagent: "review"}, false},
	} {
		if got := tc.frame.leaves(tc.held); got != tc.want {
			t.Errorf("%s: leaves = %v, want %v", name, got, tc.want)
		}
	}

	held := names{cacheKey: "K"}
	held.learn(names{thread: "T"})
	if held != (names{thread: "T", cacheKey: "K"}) {
		t.Errorf("learned names = %+v", held)
	}
}
