package payoutcheck

import (
	"context"
	"testing"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/payout"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCore struct {
	all   []payout.Payout
	calls []string
}

func (f *fakeCore) List(_ context.Context, since string) ([]payout.Payout, error) {
	f.calls = append(f.calls, since)
	var out []payout.Payout
	for _, p := range f.all {
		if p.Updated >= since {
			out = append(out, p)
		}
	}
	return out, nil
}

type memCursor struct{ c string }

func (m *memCursor) Cursor(context.Context) (string, error)      { return m.c, nil }
func (m *memCursor) SetCursor(_ context.Context, c string) error { m.c = c; return nil }

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, _, d string) { a.got = append(a.got, d) }

func known(m map[string]string) Lookup {
	return func(_ context.Context, id string) (string, bool, error) {
		a, ok := m[id]
		return a, ok, nil
	}
}

func ok(id, at string) payout.Payout {
	return payout.Payout{TransactionID: id, Amount: "1000.00", Reference: "anchor-" + id, TransferAttempts: 1, Updated: at}
}

func TestPayoutCheck(t *testing.T) {
	ctx := context.Background()
	twice := ok("w2", "2026-12-01 10:00:02.000Z")
	twice.TransferAttempts = 2
	wrongRef := ok("s1", "2026-12-01 10:00:03.000Z")
	wrongRef.Reference = "anchor-other"
	stranger := ok("x9", "2026-12-01 10:00:04.000Z")
	drift := ok("w3", "2026-12-01 10:00:04.000Z")
	drift.Amount = "1000.01"
	core := &fakeCore{all: []payout.Payout{ok("w1", "2026-12-01 10:00:01.000Z"), twice, wrongRef, stranger, drift}}

	a := &alerts{}
	cur := &memCursor{}
	c := New(core, cur, a, audit.Nop{},
		known(map[string]string{"w1": "1000", "w2": "1000", "w3": "1000"}),
		known(map[string]string{"s1": "1000.00"}))
	require.NoError(t, c.Run(ctx))
	require.Len(t, a.got, 4)
	assert.Contains(t, a.got[0], "w2")
	assert.Contains(t, a.got[0], "2 times")
	assert.Contains(t, a.got[1], "reference")
	assert.Contains(t, a.got[2], "no withdrawal or SEP-31 record")
	assert.Contains(t, a.got[3], "expected 1000")
	assert.Equal(t, "2026-12-01 10:00:04.000Z", cur.c)

	require.NoError(t, c.Run(ctx))
	assert.Len(t, a.got, 4, "payouts at the cursor are not checked twice")

	again := ok("w2", "2026-12-01 10:00:09.000Z")
	again.TransferAttempts = 2
	core.all = append(core.all, again)
	require.NoError(t, c.Run(ctx))
	assert.Len(t, a.got, 5, "a payout updated again is checked again")
}

func TestUnclaimedPayoutIsFine(t *testing.T) {
	p := ok("w1", "2026-12-01 10:00:01.000Z")
	p.TransferAttempts, p.Reference = 0, ""
	a := &alerts{}
	c := New(&fakeCore{all: []payout.Payout{p}}, &memCursor{}, a, audit.Nop{}, known(map[string]string{"w1": "1000"}))
	require.NoError(t, c.Run(context.Background()))
	assert.Empty(t, a.got)
}
