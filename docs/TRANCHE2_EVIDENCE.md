# Tranche 2 Evidence

Evidence for the SCF #45 Tranche 2 completion criteria, produced against the public testnet deployment on 9 December 2026 and updated on 22 December 2026 for the review feedback (see [Review follow-up](#review-follow-up-22-december-2026)). The raw files are in [evidence/tranche2](evidence/tranche2).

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
| Tranche 1 evidence | [TRANCHE1_EVIDENCE.md](TRANCHE1_EVIDENCE.md) |

The stellar.toml now also lists `ANCHOR_QUOTE_SERVER` and `DIRECT_PAYMENT_SERVER` at anchor.slimepay.com. Every asset is still marked `status="test"`.

## Completion criteria

| Criterion | Evidence |
|---|---|
| SEP-38 quotes | `/sep38/info` and `/sep38/prices` are live, priced from Slimepay's USDT/NGN rate. Firm quotes are used in the withdrawals below. SDF suite run for SEP-38: to follow. |
| SEP-24 withdrawal with quote acceptance | Withdrawals 1 and 2 below. Expired-quote case on the live anchor: to follow. |
| SEP-31 receive | `/sep31/info` is live for USDC and XLM with quotes supported. Partner payment `fda36c9f…` completed after the review, see [SEP-31 partner payment and webhook delivery](#sep-31-partner-payment-and-webhook-delivery). |
| Merchant checkout | Public testnet link https://slimepay.com/pay/pl_57e2fea5f8d64750. Three settled payments: one through the anchor (SEP-24 `5121a816…`), one scripted and one paid by hand from Freighter (now Varial) to a deposit address. 20 active merchants. See [Merchant checkout](#merchant-checkout). |
| Webhooks | Built and tested, see below. Three signed events delivered for the SEP-31 payment, see [SEP-31 partner payment and webhook delivery](#sep-31-partner-payment-and-webhook-delivery). |
| Monitoring and threat model | Built and tested, see below. Dashboard and refund screenshots: to follow. |
| Tranche 1 still works | SEP-6 and SEP-24 `/info` unchanged ([live-endpoints.txt](evidence/tranche2/live-endpoints.txt)). Withdrawals 1 and 2 use the same SEP-24 flow. |

## Live endpoints

Captured on 9 December 2026: [live-endpoints.txt](evidence/tranche2/live-endpoints.txt). The home domain toml, SEP-38 `/info` and `/prices`, SEP-31 `/info`, and SEP-6 and SEP-24 `/info` all return 200.

## SEP-24 withdrawals with a SEP-38 quote

A new testnet wallet for each run was funded with XLM by Friendbot and with USDC from a Tranche 1 test wallet. It then withdrew through the full flow: SEP-10 login, the identity check (local test fixtures, see [Identity checks in the demo](#identity-checks-in-the-demo)), bank details, a firm quote with a countdown, acceptance, payment with SAP's memo, payout, completion. Withdrawal 2 was done in a browser and is the one in the video. Script: [e2e.js](evidence/tranche2/e2e.js). Log of every step: [e2e-log.jsonl](evidence/tranche2/e2e-log.jsonl).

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

## Review follow-up (22 December 2026)

What changed after the Tranche 2 review, and the evidence for each point.

### Identity checks in the demo

The demo used local test fixtures. On testnet the Business Server decides with `kyc.Testnet` in `internal/kyc/dojah.go` and makes no call to Dojah, as described in [TRANCHE1_EVIDENCE.md](TRANCHE1_EVIDENCE.md). Every ID number is accepted except `00000000001` (rejected) and `00000000002` (manual review). The "Dojah sandbox" label in the first version of this document referred to the test ID used, `22222222222`, which is Dojah's published sandbox BVN. No request was sent to Dojah.

The Dojah client itself (BVN and NIN lookup, name and date of birth match, sanctions and PEP screening) is covered by the unit tests in `internal/kyc`, against a fake Dojah server.

### Dojah sandbox run through SEP-12

Testnet can now call Dojah's sandbox instead of the fixtures:

| Variable | Value |
|---|---|
| `KYC_VERIFIER` | `dojah` (default on testnet: `testnet`; mainnet must be `dojah`) |
| `DOJAH_BASE_URL` | defaults to `https://sandbox.dojah.io` on testnet and `https://api.dojah.io` on mainnet |
| `DOJAH_APP_ID`, `DOJAH_SECRET_KEY` | Dojah sandbox keys |
| `DOJAH_LOG_EXCHANGES` | `true` logs each Dojah call as a `dojah exchange` line with names, ID numbers and dates masked, and match results kept. Refused on mainnet. |

Sandbox run on 22 December 2026 (UTC), with `KYC_VERIFIER=dojah` on the testnet Business Server. Three SEP-31 receivers registered through SEP-12 between 23:13 and 23:15 UTC (`6a1c6a79-ee9d-4a17-824d-85c71a5ac14b`, `6e3e4a4a-bba0-4d9a-947b-c210bcc59c06`, `6d225ae5-cf2d-4442-bb8f-1d055c9e19ad`, see [sep31-log.jsonl](evidence/tranche2/sep31-log.jsonl)) were each checked against Dojah's sandbox with test BVN `22222222222`. Masked requests and results from the Business Server log, three pairs of calls that match the three registrations by time (the log lines do not carry the customer id): [dojah-sandbox-exchanges.log](evidence/tranche2/dojah-sandbox-exchanges.log).

| Call | Result |
|---|---|
| `GET /api/v1/kyc/bvn` | 200. First name, last name and date of birth all match (`status: true`, name confidence 100). |
| `POST /api/v2/aml/screening` (PEP and sanctions) | 200. `match_status: Unknown`, one possible result, `risk_level: Unknown`. |

Since the screening did not return "No Match", each receiver went to manual review (`PROCESSING`, "screening result needs manual review"). Testnet was then switched back to the fixtures for the SEP-31 payment.

### SEP-31 partner payment and webhook delivery

A sending partner pays a receiver in Nigeria through SEP-31, with its webhook registered first. The partner here is the script below, acting as a sending anchor from a new testnet account. Script: [sep31-e2e.js](evidence/tranche2/sep31-e2e.js). Steps:

1. `setup`: a new partner wallet, funded with XLM by Friendbot and USDC from a Tranche 1 test wallet.
2. `webhook`: SEP-10 login as the partner, then `POST /partner/webhook` on the Business Server (`https://stellar-anchor-production.up.railway.app`) with an HTTPS URL. The anchor returns the signing secret once.
3. `customers`: SEP-12 `PUT /customer` for a `sep31-sender` and a `sep31-receiver` (test identity and bank account).
4. `send`: a firm SEP-38 quote with `context=sep31`, then `POST /sep31/transactions`.
5. `pay`: once the transaction is `pending_sender`, pay `amount_in` USDC to `stellar_account_id` with `stellar_memo`.
6. `wait`: poll until `completed`, and save the SAP record.
7. `deliveries`: the events the partner endpoint received, each signature checked with the secret. With `ADMIN_API_SECRET` set, it also adds the anchor's own record of every attempt from `GET /admin/webhooks/transactions/{id}/deliveries`.

Run on 22 December 2026 (UTC). Log of every step: [sep31-log.jsonl](evidence/tranche2/sep31-log.jsonl). The log also holds the earlier attempts. They include the registrations in [Dojah sandbox run through SEP-12](#dojah-sandbox-run-through-sep-12), and two problems that were fixed before the completed run: SAP's ownership check refused new SEP-31 customers (fixed in `1183d2c`), and SAP still requires the deprecated `fields` object on `POST /sep31/transactions`.

| | SEP-31 payment |
|---|---|
| Partner account | `GAHLL5WT4XDIBDAKUWKV42EGJIXHKD6V7UVGG3O7DENZW4FG5GCZC6PF` |
| Partner id (webhook) | `7cb472aa-4c49-45d0-9ce7-6b89a5e27c8e` |
| Sender, receiver (SEP-12) | `d15c66b9-fdeb-44a7-a592-458f8e5221c1`, `37f459ce-360d-48e0-8f35-90a09c952e9b` (receiver `ACCEPTED`) |
| Quote (SEP-38, `context=sep31`) | `7f6b6fe9-111c-433e-933d-240af48d869d`: 5 USDC for NGN 6,982.15 |
| SAP transaction | `fda36c9f-5ba9-4b38-862e-87563df0f2e6` |
| Memo (id) | `8226607166067666427` |
| Stellar payment | [57ec445b…0ed9](https://stellar.expert/explorer/testnet/tx/57ec445b6bd303e1480565af7ce6aa0196bddded77cbce945216c77ff43a0ed9), 5 USDC to the distribution account |
| Payout reference | `anchor-fda36c9f-5ba9-4b38-862e-87563df0f2e6` |
| Final status | `completed` at 23:27:07 UTC, 17 seconds after the transaction started |
| SAP record | [sep31-transaction-fda36c9f…json](evidence/tranche2/sep31-transaction-fda36c9f-5ba9-4b38-862e-87563df0f2e6.json) |

Webhook delivery record. Each event was delivered on the first attempt. The anchor's record comes from `GET /admin/webhooks/transactions/{id}/deliveries`, and each signature was checked by the partner with its secret:

| Event | Event id | Queued (UTC) | Delivered (UTC) | Attempts | Response | Signature |
|---|---|---|---|---|---|---|
| `transaction.pending_receiver` | `evt_cc78ede054bb59a32091b323` | 23:27:01 | 23:27:20 | 1 | 200 | valid |
| `transaction.payout_sent` | `evt_4a59e0623ec05b46833d8d89` | 23:27:07 | 23:27:21 | 1 | 200 | valid |
| `transaction.completed` | `evt_035ee4deef4dd78262b4ce66` | 23:27:08 | 23:27:21 | 1 | 200 | valid |

The anchor's record and the events as the partner received them, with their bodies: [sep31-webhook-deliveries-fda36c9f…json](evidence/tranche2/sep31-webhook-deliveries-fda36c9f-5ba9-4b38-862e-87563df0f2e6.json).

### SDKs and API docs

- JavaScript SDK: [`@tineon/t9n` on npm](https://www.npmjs.com/package/@tineon/t9n) (0.2.3, with XLM). Install with `npm install @tineon/t9n`. T9N (Tineon) is the name of Slimepay's checkout product, and the package is published by Slimepay's npm account.
- Python SDK: https://github.com/slimepay/t9n-python, installed with `pip install "git+https://github.com/slimepay/t9n-python@v0.1.0"`. Server-side checkout sessions, verification and webhook signature checks. Its tests include the published signature test vector.
- API docs: https://slimepay.com/merchant/docs, with [Testing](https://slimepay.com/merchant/docs/testing) and [Quickstart](https://slimepay.com/merchant/docs/quickstart). Slimepay has no separate sandbox mode yet: keys are live keys, and a checkout session costs nothing until crypto is sent, as the testing page explains.

### Merchant checkout

Public testnet checkout link, open to anyone: **https://slimepay.com/pay/pl_57e2fea5f8d64750** (NGN 2,000, paid in XLM, merchant `slimepayfinancelimited`). Pick XLM, then either:

- **Pay with Stellar**: connect Freighter or LOBSTR (Stellar Wallets Kit), confirm the anchor's firm quote, sign one payment to the distribution account. This is the anchor path: SEP-10, SEP-24 with a SEP-38 quote, payout to the merchant's bank.
- **Send to an address**: copy a deposit address into any testnet wallet, then press "I've sent the payment". While the anchor is on testnet, core watches these addresses on testnet and settles them as test payments with no sweep and no naira payout. The page shows a Testnet badge.

Screenshots of the live link on 24 December 2026: [checkout](evidence/tranche2/checkout) (desktop and mobile, `01` to `07`).

Two payments made against the live link on 23 December 2026 (UTC), each from a new testnet wallet funded by Friendbot. They were made by scripts that call the same endpoints as the page and the SEP-24 popup, not by clicking through a wallet extension: [pay-with-stellar-e2e.js](evidence/tranche2/checkout/pay-with-stellar-e2e.js), [address-e2e.js](evidence/tranche2/checkout/address-e2e.js).

| | Pay with Stellar | Send to an address |
|---|---|---|
| Checkout session | `cs_4b1d26b339c442f496d121660b2bd150` | `cs_9d8890a8124d475bbbc4c35683b6327f` |
| Shopper wallet | `GDIOEGAZCZ33CUCRDVVF5GGU6Q3DCAP7KCRBK2NQK4DMYIF46W7WJ437` | `GDYWOVNUF75I7WMWLMFFX3VKEE7XM5HYWTLN6ST5MR72LE7CFJXPNHYA` |
| SAP transaction (SEP-24) | `5121a816-10c2-43f2-b279-903aa1466849` | none, custodial deposit address |
| Quote (SEP-38) | `68ce541f-9268-4ca4-8367-511ca1ade1b1`: 8 XLM for NGN 2,000.00 | 12.45 XLM at core's XLM/NGN rate |
| Paid to | distribution account `GBHZ…TWGE`, memo `1778246686539504731` | deposit address `GBR6GXLFYPFQWGIOC6P56GD3R4Z56BKAIALPII66GVBABFEQJAO2LXKX` |
| Stellar payment | [3448fa28…d00b](https://stellar.expert/explorer/testnet/tx/3448fa28d4195dd87fb5acf21d1caddb960b4efc400cc76fe56a35d64243d00b) at 22:55:45 UTC | [73c1650f…d3e8](https://stellar.expert/explorer/testnet/tx/73c1650f752a8c322c3c0fd7a146fc61fdb4f1707f1942230c60bdf70d51d3e8) at 23:36:05 UTC |
| Result | SEP-24 `completed`, session `settled` at 22:56:00 UTC, payout reference `anchor-5121a816-10c2-43f2-b279-903aa1466849` | session `settled` at 23:36:08 UTC, marked as a test payment |
| Log | [pay-with-stellar-log.txt](evidence/tranche2/checkout/pay-with-stellar-log.txt) | [address-log.txt](evidence/tranche2/checkout/address-log.txt) |

In the merchant dashboard, testnet payments carry a Testnet tag under Settlements, and the details view links the Stellar transaction to the testnet explorer.

A third payment was made by hand on 24 December 2026 from Freighter (now Varial) on testnet, funded by Friendbot. The wallet sent 12.5 XLM to the deposit address on the link, the pay page showed "Payment received", and the merchant dashboard showed the session as Settled with the Testnet tag. Video of the whole run: https://drive.google.com/file/d/1MYIR6uhhhzeQzZBQnINeYbR_BIskdIGR/view?usp=sharing

| | Freighter (Varial) payment |
|---|---|
| Checkout session | `cs_9a7fabc8dd084766a85a871700585e02` |
| Shopper wallet | `GB23XANNGJEPSQSPH3EBMEAICLFXKGXYQWNMHNZGXJUGZKBM5NM3RQ6L` |
| Paid to | deposit address `GBR6GXLFYPFQWGIOC6P56GD3R4Z56BKAIALPII66GVBABFEQJAO2LXKX` |
| Stellar payment | [6e921fbe…318b](https://stellar.expert/explorer/testnet/tx/6e921fbe2a98cbb912ae86113bb027bcbef426934ff0965667afcc78d555318b), 12.5 XLM at 00:50:18 UTC |
| Result | session `settled` at 00:50:35 UTC, NGN 2,000.00, marked as a test payment |

Merchant count. The admin merchant list on 24 December 2026 shows 20 active merchants across two screenshots: [08-admin-merchants-redacted-1.png](evidence/tranche2/checkout/08-admin-merchants-redacted-1.png) (15 merchants, created April to December 2026) and [09-admin-merchants-redacted-2.png](evidence/tranche2/checkout/09-admin-merchants-redacted-2.png) (5 merchants, created March 2026).

How merchants qualify. A merchant can take Pay with Stellar payments once it has passed Slimepay's tier 1 KYC (Dojah, in core) and has a default NGN bank account. Core registers the merchant as the anchor's payee and states that tier 1 was passed. The anchor accepts that statement on the merchant payee route, which only core can call, instead of running its own identity check again. Every other anchor customer still goes through Dojah.
