package refund

import (
	"context"

	"aidmedium/stellar-anchor/internal/sap"
	"aidmedium/stellar-anchor/internal/sep31"
)

// AnyMemos knows a memo if any of its sources does.
type AnyMemos []Memos

func (a AnyMemos) KnowsMemo(ctx context.Context, memo string) (bool, error) {
	for _, m := range a {
		if known, err := m.KnowsMemo(ctx, memo); err != nil || known {
			return known, err
		}
	}
	return false, nil
}

type Lister interface {
	ListTransactions(ctx context.Context, sep string, statuses []string, page, pageSize int) ([]sap.Transaction, error)
}

// SAPScan looks for the memo among the open transactions of each SEP in SAP,
// for payments SAP knows about before the Business Server has a record.
type SAPScan struct {
	Platform Lister
	Seps     []string
}

func (s SAPScan) KnowsMemo(ctx context.Context, memo string) (bool, error) {
	for _, sep := range s.Seps {
		if known, err := sep31.ScanSAP(ctx, s.Platform, sep, memo); err != nil || known {
			return known, err
		}
	}
	return false, nil
}
