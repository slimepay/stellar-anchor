// Pay a SlimePay payment link with "Pay with Stellar", doing what the pay page
// and the anchor popup do, with a throwaway testnet wallet.
// Usage: node checkout-e2e.js <linkId> [XLM|USDC]
const { createRequire } = require("module");
const req = createRequire("C:/Users/NMIT/Desktop/slimepay-core/package.json");
const { Keypair, Horizon, TransactionBuilder } = req("@stellar/stellar-sdk");

const CORE = "https://server.slimepay.com";
const LINK = process.argv[2];
const ASSET = (process.argv[3] || "XLM").toUpperCase();
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const log = (step, data) => console.log(new Date().toISOString(), step, typeof data === "string" ? data : JSON.stringify(data));

async function json(res, what) {
  const text = await res.text();
  let body;
  try { body = JSON.parse(text); } catch { body = text; }
  if (!res.ok) throw new Error(`${what}: ${res.status} ${typeof body === "string" ? body.slice(0, 400) : JSON.stringify(body)}`);
  return body;
}

(async () => {
  const cfg = await json(await fetch(`${CORE}/api/merchant/checkout/stellar/config`), "stellar config");
  const anchor = cfg.anchorUrl;
  const passphrase = cfg.networkPassphrase;
  const horizon = new Horizon.Server(cfg.horizonUrl);
  log("config", { anchor, network: cfg.network });

  const kp = Keypair.random();
  await json(await fetch(`https://friendbot.stellar.org/?addr=${kp.publicKey()}`), "friendbot");
  log("wallet", kp.publicKey());

  const challenge = await json(await fetch(`${anchor}/auth?account=${kp.publicKey()}`), "sep10 challenge");
  const ctx = TransactionBuilder.fromXDR(challenge.transaction, challenge.network_passphrase || passphrase);
  ctx.sign(kp);
  const { token: jwt } = await json(await fetch(`${anchor}/auth`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ transaction: ctx.toXDR() }),
  }), "sep10 token");
  log("sep10", "signed in");

  const session = await json(await fetch(`${CORE}/api/merchant/payment-links/${LINK}/activate`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ customerEmail: "checkout-test@example.com" }),
  }), "activate link");
  const pk = { "x-public-key": session.publicKey, "Content-Type": "application/json" };
  log("session", { sessionId: session.sessionId, amountFiat: session.amountFiat, currencies: session.currencies });

  const order = await json(await fetch(`${CORE}/api/merchant/checkout/sessions/${session.sessionId}/stellar-order`, {
    method: "POST", headers: pk, body: JSON.stringify({ asset: ASSET }),
  }), "stellar order");
  log("order", { asset: order.asset, amountNgn: order.amountNgn, merchant: order.merchantName });

  const a = cfg.assets[ASSET];
  const auth = { Authorization: `Bearer ${jwt}`, "Content-Type": "application/json" };
  const started = await json(await fetch(`${anchor}/sep24/transactions/withdraw/interactive`, {
    method: "POST", headers: auth,
    body: JSON.stringify({ asset_code: a.code, ...(a.issuer ? { asset_issuer: a.issuer } : {}), account: kp.publicKey(), lang: "en" }),
  }), "sep24 withdraw");
  log("sep24", { id: started.id });

  const popupUrl = `${started.url}${started.url.includes("?") ? "&" : "?"}order=${encodeURIComponent(order.orderToken)}`;
  const page = await (await fetch(popupUrl)).text();
  const field = (n) => (page.match(new RegExp(`name="${n}" value="([^"]*)"`)) || [])[1];
  const quoteId = field("quote_id");
  if (!quoteId) throw new Error(`quote page had no quote: ${page.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").slice(0, 400)}`);
  const shown = page.replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim();
  log("quote", { quoteId, page: shown.slice(0, 300) });

  const form = new URLSearchParams({ transaction_id: field("transaction_id"), token: field("token"), step: "accept", quote_id: quoteId });
  const accepted = await fetch(popupUrl.split("?")[0], { method: "POST", headers: { "Content-Type": "application/x-www-form-urlencoded" }, body: form });
  log("accept", `${accepted.status} ${(await accepted.text()).replace(/<[^>]+>/g, " ").replace(/\s+/g, " ").trim().slice(0, 200)}`);

  let tx;
  for (let i = 0; i < 30; i++) {
    tx = (await json(await fetch(`${anchor}/sep24/transaction?id=${started.id}`, { headers: auth }), "sep24 status")).transaction;
    if (tx.status === "pending_user_transfer_start") break;
    await sleep(2000);
  }
  if (tx.status !== "pending_user_transfer_start") throw new Error(`transaction stuck at ${tx.status}`);
  log("ready", { amount_in: tx.amount_in, amount_out: tx.amount_out, to: tx.withdraw_anchor_account, memo: tx.withdraw_memo });

  const built = await json(await fetch(`${CORE}/api/merchant/checkout/stellar/payment-transaction`, {
    method: "POST", headers: pk,
    body: JSON.stringify({ source: kp.publicKey(), destination: tx.withdraw_anchor_account, asset: ASSET, amount: tx.amount_in, memo: tx.withdraw_memo ?? "", memoType: tx.withdraw_memo_type ?? "text" }),
  }), "build payment");
  const ptx = TransactionBuilder.fromXDR(built.xdr, built.networkPassphrase || passphrase);
  ptx.sign(kp);
  const sent = await horizon.submitTransaction(ptx);
  log("paid", { hash: sent.hash });

  let sync;
  for (let i = 0; i < 60; i++) {
    tx = (await json(await fetch(`${anchor}/sep24/transaction?id=${started.id}`, { headers: auth }), "sep24 status")).transaction;
    sync = await fetch(`${CORE}/api/merchant/checkout/sessions/${session.sessionId}/stellar-sync`, { method: "POST", headers: pk, body: "{}" }).then((r) => r.json()).catch(() => null);
    log("wait", { sep24: tx.status, core: sync?.sessionStatus ?? sync });
    if (sync?.sessionStatus === "settled" || ["error", "expired", "refunded"].includes(tx.status)) break;
    await sleep(5000);
  }
  const final = await json(await fetch(`${CORE}/api/merchant/checkout/sessions/${session.sessionId}`, { headers: pk }), "session");
  log("final", { sep24: tx.status, stellar_tx: tx.stellar_transaction_id, session: final.status ?? final, sync });
})().catch((e) => { console.error("FAILED", e.message); process.exit(1); });
