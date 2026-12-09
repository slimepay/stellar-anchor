package tracker

import (
	"context"

	"aidmedium/stellar-anchor/internal/sap"
)

// RecordingPlatform is the Platform API client with every status change the
// Business Server makes recorded as it is made. The processors use it in
// place of the plain client and do not change.
type RecordingPlatform struct {
	*sap.Client
	T *Tracker
}

func (p RecordingPlatform) RequestOnchainFunds(ctx context.Context, r sap.RequestOnchainFunds) (*sap.Transaction, error) {
	tx, err := p.Client.RequestOnchainFunds(ctx, r)
	if err == nil {
		status := tx.Status
		if status == "" {
			status = sap.StatusPendingUserTransferStart
		}
		p.T.Observe(ctx, r.TransactionID, status, "")
	}
	return tx, err
}

func (p RecordingPlatform) NotifyOffchainFundsPending(ctx context.Context, id, externalID, message string) error {
	err := p.Client.NotifyOffchainFundsPending(ctx, id, externalID, message)
	if err == nil {
		p.T.Observe(ctx, id, sap.StatusPendingExternal, externalID)
	}
	return err
}

func (p RecordingPlatform) NotifyOffchainFundsSent(ctx context.Context, id, externalID, message string) error {
	err := p.Client.NotifyOffchainFundsSent(ctx, id, externalID, message)
	if err == nil {
		p.T.Observe(ctx, id, sap.StatusCompleted, externalID)
	}
	return err
}

func (p RecordingPlatform) NotifyTransactionError(ctx context.Context, id, message string) error {
	err := p.Client.NotifyTransactionError(ctx, id, message)
	if err == nil {
		p.T.Observe(ctx, id, sap.StatusError, "")
	}
	return err
}

func (p RecordingPlatform) NotifyTransactionOnHold(ctx context.Context, id, message string) error {
	err := p.Client.NotifyTransactionOnHold(ctx, id, message)
	if err == nil {
		p.T.Observe(ctx, id, sap.StatusOnHold, "")
	}
	return err
}
