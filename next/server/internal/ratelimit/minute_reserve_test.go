package ratelimit

import (
	"testing"
	"time"
)

func TestRetryAfterTokens(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	m.AddTokens(ctx, 1, 50)
	at(20 * time.Second)
	m.AddTokens(ctx, 1, 50)
	at(30 * time.Second)
	if _, ok, retry, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 40); ok || retry != 33*time.Second {
		t.Fatal(ok, retry)
	}
	if _, ok, retry, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 60); ok || retry != 51*time.Second {
		t.Fatal(ok, retry)
	}
}

func TestReserveAndSettle(t *testing.T) {
	m, _, at := newMinute(t, "account")
	ctx := t.Context()
	tpm := func() int64 {
		t.Helper()
		u, err := m.Usage(ctx, []int64{1})
		if err != nil {
			t.Fatal(err)
		}
		return u[1].TPM
	}

	// Concurrent requests see each other's reservation.
	first, ok, _, err := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 60)
	if !ok || err != nil || tpm() != 60 || !first.At.Equal(base) {
		t.Fatal(ok, err, tpm(), first)
	}
	if _, ok, retry, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 60); ok || retry != 63*time.Second {
		t.Fatal("reservation over the cap passed", ok, retry)
	}
	// Settling swaps the amount in the request's segment.
	at(10 * time.Second)
	m.Settle(ctx, first, 10)
	if tpm() != 10 {
		t.Fatal("settled", tpm())
	}
	second, ok, _, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 60)
	if !ok {
		t.Fatal("room left by the settlement not usable")
	}
	// A failure returns the reservation; the request stays counted.
	m.Settle(ctx, second, 0)
	u, _ := m.Usage(ctx, []int64{1})
	if u[1].TPM != 10 || u[1].RPM != 2 {
		t.Fatal(u)
	}
	at(63 * time.Second)
	if tpm() != 0 {
		t.Fatal("settled tokens are dated from the request's start", tpm())
	}

	// A reservation larger than the cap passes an empty window, alone.
	big, ok, _, _ := m.ReserveAll(ctx, []Limits{{ID: 2, TPM: 100}}, Session{}, 500)
	if !ok || big.Items[0].Tokens != 100 {
		t.Fatal(ok, big)
	}
	if _, ok, _, _ := m.ReserveAll(ctx, []Limits{{ID: 2, TPM: 100}}, Session{}, 1); ok {
		t.Fatal("cap full of a reservation still admits")
	}
	if ok, _, _ := m.Admit(ctx, 2, 0, 100); ok {
		t.Fatal("full cap admits a request reserving nothing")
	}
}

// A segment never counts less than nothing, even if a hold settles twice.
func TestSettleNeverNegative(t *testing.T) {
	m, rdb, _ := newMinute(t, "account")
	ctx := t.Context()
	hold, _, _, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 60)
	m.Settle(ctx, hold, 0)
	m.Settle(ctx, hold, 0)
	if n, _ := rdb.HLen(ctx, Key("account", 1, Tokens)).Result(); n != 0 {
		t.Fatal("empty segment kept", n)
	}
	if _, ok, _, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 100}}, Session{}, 100); !ok {
		t.Fatal("a negative segment")
	}
	if u, _ := m.Usage(ctx, []int64{1}); u[1].TPM != 100 {
		t.Fatal(u)
	}
}

func TestSettleAfterTheReservationLeftTheWindow(t *testing.T) {
	m, rdb, at := newMinute(t, "account")
	ctx := t.Context()
	over, _, _, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 1000}}, Session{}, 100)
	under, _, _, _ := m.ReserveAll(ctx, []Limits{{ID: 1, TPM: 1000}}, Session{}, 100)
	// A stream of three minutes: only what exceeds the reservation still
	// counts, in the current segment.
	at(3 * time.Minute)
	m.Settle(ctx, over, 150)
	m.Settle(ctx, under, 20)
	if u, _ := m.Usage(ctx, []int64{1}); u[1].TPM != 50 {
		t.Fatal(u)
	}
	if n, _ := rdb.HLen(ctx, Key("account", 1, Tokens)).Result(); n != 1 {
		t.Fatal("old reservations left behind", n)
	}
}

func TestReserveOnlyWhereATPMCapApplies(t *testing.T) {
	m, _, _ := newMinute(t, "account")
	ctx := t.Context()
	sets := []Limits{{ID: 1}, {ID: 1, Sub: "m:a", TPM: 100}}
	hold, ok, _, _ := m.ReserveAll(ctx, sets, Session{}, 40)
	if !ok || hold.Items[0].Tokens != 0 || hold.Items[1].Tokens != 40 {
		t.Fatal(ok, hold)
	}
	u, _ := m.UsageOf(ctx, sets)
	if u[0].TPM != 0 || u[1].TPM != 40 {
		t.Fatal(u)
	}
	m.Settle(ctx, hold, 30)
	u, _ = m.UsageOf(ctx, sets)
	if u[0].TPM != 30 || u[1].TPM != 30 {
		t.Fatal(u)
	}
}
