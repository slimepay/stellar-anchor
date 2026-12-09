package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRefundScanSeps(t *testing.T) {
	assert.Equal(t, []string{"24", "6"}, refundScanSeps(false))
	assert.Equal(t, []string{"24", "6", "31"}, refundScanSeps(true))
}
