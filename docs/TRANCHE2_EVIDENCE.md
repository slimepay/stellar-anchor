# Tranche 2 Evidence

Evidence for the SCF #45 Tranche 2 completion criteria, produced against the public testnet deployment on 9 December 2026. The raw files are in [evidence/tranche2](evidence/tranche2).

## Links

| What | Where |
|---|---|
| Repository | https://github.com/slimepay/stellar-anchor (this repo, `main`) |
| Core repository | https://github.com/slimepay/slimepay-core (`main`) |
| stellar.toml on the home domain | https://slimepay.com/.well-known/stellar.toml |
| Anchor endpoint (SAP) | https://anchor.slimepay.com |
| SEP-38 info | https://anchor.slimepay.com/sep38/info |
| SEP-31 info | https://anchor.slimepay.com/sep31/info |
| Merchant docs | https://slimepay.com/merchant/docs |
| Testing and quickstart docs | https://slimepay.com/merchant/docs/testing, https://slimepay.com/merchant/docs/quickstart |
| JavaScript SDK | [`@tineon/t9n` on npm](https://www.npmjs.com/package/@tineon/t9n), source: https://github.com/slimepay/slimepay-core/tree/main/merchant-services/checkout-sdk |
| Python SDK | https://github.com/slimepay/slimepay-core/tree/main/merchant-services/python-sdk |
| Tranche 1 evidence | [TRANCHE1_EVIDENCE.md](TRANCHE1_EVIDENCE.md) |

The stellar.toml now also lists `ANCHOR_QUOTE_SERVER` and `DIRECT_PAYMENT_SERVER` at anchor.slimepay.com. Every asset is still marked `status="test"`.

## Completion criteria

| Criterion | Evidence |
|---|---|
| SEP-38 quotes | `/sep38/info` and `/sep38/prices` are live, priced from Slimepay's USDT/NGN rate. Firm quotes are used in the withdrawals below. SDF suite run for SEP-38: to follow. |
| SEP-24 withdrawal with quote acceptance | Withdrawals 1 and 2 below. Expired-quote case on the live anchor: to follow. |
| SEP-31 receive | `/sep31/info` is live for USDC and XLM with quotes supported. Partner transaction: see [SEP-31 partner payment](#sep-31-partner-payment). |
| Merchant checkout | Built and deployed (Pay with Stellar on payment links). Live merchant checkouts: to follow. |
| Webhooks | Built and tested, see below. Live delivery record: with the [SEP-31 partner payment](#sep-31-partner-payment). |
| Monitoring and threat model | Built and tested, see below. Dashboard and refund screenshots: to follow. |
| Tranche 1 still works | SEP-6 and SEP-24 `/info` unchanged ([live-endpoints.txt](evidence/tranche2/live-endpoints.txt)). Withdrawals 1 and 2 use the same SEP-24 flow. |

## Live endpoints

Captured on 9 December 2026: [live-endpoints.txt](evidence/tranche2/live-endpoints.txt). The home domain toml, SEP-38 `/info` and `/prices`, SEP-31 `/info`, and SEP-6 and SEP-24 `/info` all return 200.

## SEP-24 withdrawals with a SEP-38 quote

A new testnet wallet for each run was funded with XLM by Friendbot and with USDC from a Tranche 1 test wallet. It then withdrew through the full flow: SEP-10 login, the identity check (local test fixtures, see [Identity verification](#identity-verification-sep-12)), bank details, a firm quote with a countdown, acceptance, payment with SAP's memo, payout, completion. Withdrawal 2 was done in a browser and is the one in the video. Script: [e2e.js](evidence/tranche2/e2e.js). Log of every step: [e2e-log.jsonl](evidence/tranche2/e2e-log.jsonl).

| | Withdrawal 1 | Withdrawal 2 (video) |
|---|---|---|
| Wallet | `GBUEX2GXOHAPA4BHMK57GE5S37TVYGUCH6SSJHDNNKHXNLITWNYXJHU5` | `GAUFBCUMEZ3LZXETODH7T64WWQQ4DMGODZRSXBDBX3RCX552K6SB56AE` |
| SAP transaction | `398b4626-c579-451f-bff0-dd2f1916ca86` | `a81c67bf-8907-4d7e-bbfa-926cbf5dcdaa` |
| Quote | `868f8391-1960-4332-bee9-547575449bc1` | accepted on the page, shown in the video |
| Sent | 5 USDC | 5 USDC |
| Paid out | NGN 6,823.65 | NGN 6,822.85 |
| Memo (id) | `8698156290096448213` | `6734875981434085447` |
| Stellar payment | [3eae75c3…7f12](https://stellar.expert/explorer/testnet/tx/3eae75c333b646f33d10da17698cb5862840410125160d6dd901be4434697f12), ledger 6165219 at 20:55:45 UTC | [3769b74f…94f1](https://stellar.expert/explorer/testnet/tx/3769b74f94f854c6b623a7b5ca670290779be9d920162ef595e4f2a7460c94f1), ledger 6165674 at 21:33:40 UTC |
| Payout reference | `anchor-398b4626-c579-451f-bff0-dd2f1916ca86` | `anchor-a81c67bf-8907-4d7e-bbfa-926cbf5dcdaa` |
| Final status | `completed` at 20:55:54 UTC | `completed` at 21:33:54 UTC |
| SAP record | [transaction-398b4626…json](evidence/tranche2/transaction-398b4626-c579-451f-bff0-dd2f1916ca86.json) | [transaction-a81c67bf…json](evidence/tranche2/transaction-a81c67bf-8907-4d7e-bbfa-926cbf5dcdaa.json) |

Both payments were checked on Horizon: successful, 5 USDC (issuer `GBBD…FLA5`) to the distribution account `GBHZJYFAUF3QK47NQQAGWAOUOXFMY6DQ2UUX6IJUDPCKDKKMU4FKTWGE`, with the memo SAP gave. In each case the naira paid out is the amount on the accepted quote.

Two other withdrawals started that evening, `722593ec-8527-4962-9bcd-7c6c45f39fc8` and `791bd0ca-08a1-443a-968f-c0f7d8517878`, stopped before payment during recording retakes. No funds were sent for them.

## Identity verification (SEP-12)

Correction: an earlier version of this document said these withdrawals used Dojah's sandbox. They did not. On testnet the Business Server decides with local test fixtures (`kyc.Testnet` in `internal/kyc/dojah.go`) and makes no call to Dojah, as described in [TRANCHE1_EVIDENCE.md](TRANCHE1_EVIDENCE.md). Every ID number is accepted except `00000000001` (rejected) and `00000000002` (manual review). The test ID `22222222222` in the withdrawals is Dojah's published sandbox BVN, but no request was sent to Dojah.

The Dojah client itself (BVN and NIN lookup, name and date of birth match, sanctions and PEP screening) is covered by the unit tests in `internal/kyc`, against a fake Dojah server.

To show the integration against Dojah, testnet can now call Dojah's sandbox instead of the fixtures:

| Variable | Value |
|---|---|
| `KYC_VERIFIER` | `dojah` (default on testnet: `testnet`; mainnet must be `dojah`) |
| `DOJAH_BASE_URL` | defaults to `https://sandbox.dojah.io` on testnet and `https://api.dojah.io` on mainnet |
| `DOJAH_APP_ID`, `DOJAH_SECRET_KEY` | Dojah sandbox keys |
| `DOJAH_LOG_EXCHANGES` | `true` logs each Dojah call as a `dojah exchange` line with names, ID numbers and dates masked, and match results kept. Refused on mainnet. |

Sandbox run: to follow, with the masked request and result tied to the SEP-12 customer it was made for.

## SEP-31 partner payment

A sending partner pays a receiver in Nigeria through SEP-31, with its webhook registered first. Script: [sep31-e2e.js](evidence/tranche2/sep31-e2e.js). Steps:

1. `setup`: a new partner wallet, funded with XLM by Friendbot and USDC from a Tranche 1 test wallet.
2. `webhook`: SEP-10 login as the partner, then `POST /partner/webhook` on the Business Server (`https://stellar-anchor-production.up.railway.app`) with an HTTPS URL. The anchor returns the signing secret once.
3. `customers`: SEP-12 `PUT /customer` for a `sep31-sender` and a `sep31-receiver` (test identity and bank account).
4. `send`: a firm SEP-38 quote with `context=sep31`, then `POST /sep31/transactions`.
5. `pay`: once the transaction is `pending_sender`, pay `amount_in` USDC to `stellar_account_id` with `stellar_memo`.
6. `wait`: poll until `completed`, and save the SAP record.
7. `deliveries`: the events the partner endpoint received, each signature checked with the secret, and the anchor's own record of every attempt from `GET /admin/webhooks/transactions/{id}/deliveries`.

Run, transaction, payment, and webhook delivery record: to follow.

## Tests

`go test ./...` passes in this repository: [go-test-stellar-anchor.txt](evidence/tranche2/go-test-stellar-anchor.txt). In slimepay-core, the packages changed for this tranche pass: [go-test-slimepay-core.txt](evidence/tranche2/go-test-slimepay-core.txt).

The threat model cases, run verbose in [go-test-threat-model.txt](evidence/tranche2/go-test-threat-model.txt) (45 tests, all pass):

| Case | Test |
|---|---|
| Duplicate payout is reported | `TestPayoutCheck` |
| A quote binds once and is refused after it expires | `TestUseBindsOnceAndRefusesExpired` |
| Webhook signature matches the published test vectors | `TestPublishedVectors` |
| A refund needs two different admins | `TestTwoAdminsRefund`, `TestSameAdminRefused` |
| A refund is cancelled if the memo is found at approval | `TestMemoFoundAtApprovalCancels` |
| A SEP-10 challenge cannot be exchanged twice | `TestSameChallengeRefusedTwice` |

## Changes

In this repository, each part is behind its own flag, so with the flags off the anchor behaves as in Tranche 1.

| Commit | Change |
|---|---|
| `774d19c` | SEP-38: SAP's `GET /rate` callback, indicative and firm quotes, and a check that the funds received match the quote. |
| `c4daafe` | SEP-31 receive: receiver KYC check, payment with a generated memo, payout through core, reconciliation. |
| `9215dcd` | Merchant checkout orders signed by core and bound to one transaction, and the quote step on the SEP-24 page. |
| `57b77cd` | Refund review: one admin marks, a second approves, the memo is checked again at approval. |
| `12ac74c` | Partner webhooks signed with HMAC-SHA256, retried on a schedule, HTTPS only. |
| `00be37b`, `d718eb6` | Transaction status history, observer health check, duplicate payout check, failed KYC alert. |
| `c9ef3de` | Guard that refuses a reused SEP-10 challenge. |
| `35306ec`, `c854710`, `19cb7d6`, `e0eccea` | Flags, client updates, typed KYC fields, wiring. |

In slimepay-core: `e216226` adds Stellar checkout, the USDT/NGN rate endpoint the anchor prices from, and the admin endpoints. `6b36fbd` adds Pay with Stellar (Freighter and Lobstr) to payment links. `f4fc249` adds merchant verification.
