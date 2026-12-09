package kycwatch

import (
	"context"
	"testing"
	"time"

	"aidmedium/stellar-anchor/internal/audit"
	"aidmedium/stellar-anchor/internal/customer"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type decisions []audit.Entry

func (d decisions) Rejections(_ context.Context, since time.Time) ([]audit.Entry, error) {
	var out []audit.Entry
	for _, e := range d {
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out, nil
}

type customers map[string]*customer.Customer

func (c customers) Get(_ context.Context, id string) (*customer.Customer, error) {
	if x, ok := c[id]; ok {
		return x, nil
	}
	return nil, customer.ErrNotFound
}

type alerts struct{ got []string }

func (a *alerts) Alert(_ context.Context, _, d string) { a.got = append(a.got, d) }

func TestRepeatedRejections(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	cs := customers{
		"c1": {Account: "GA", Fields: map[string]string{"id_number": "22222222222"}},
		"c2": {Account: "GB", Fields: map[string]string{"id_number": "22222222222"}},
		"c3": {Account: "GC", Fields: map[string]string{"id_number": "22222222222"}},
		"c4": {Account: "GD", Fields: map[string]string{"id_number": "33333333333"}},
	}
	typed := customers{"t1": {Account: "GD", Fields: map[string]string{}}}
	d := decisions{
		{At: now.Add(-time.Hour), CustomerID: "c1"},
		{At: now.Add(-2 * time.Hour), CustomerID: "c2"},
		{At: now.Add(-3 * time.Hour), CustomerID: "c3"},
		{At: now.Add(-time.Hour), CustomerID: "c4"},
		{At: now.Add(-time.Hour), CustomerID: "c4"},
		{At: now.Add(-25 * time.Hour), CustomerID: "t1"},
		{At: now.Add(-time.Minute), CustomerID: "gone"},
	}
	a := &alerts{}
	w := New(d, a, cs, typed)
	w.now = func() time.Time { return now }

	require.NoError(t, w.Run(context.Background()))
	require.Len(t, a.got, 1, "three on one ID number; GD has two inside the window")
	assert.Contains(t, a.got[0], "3 rejections")
	assert.NotContains(t, a.got[0], "22222222222")

	require.NoError(t, w.Run(context.Background()))
	assert.Len(t, a.got, 1, "one alert per burst")

	w.decisions = append(d, audit.Entry{At: now.Add(-time.Minute), CustomerID: "t1"})
	require.NoError(t, w.Run(context.Background()))
	require.Len(t, a.got, 2)
	assert.Contains(t, a.got[1], "account GD")
}
