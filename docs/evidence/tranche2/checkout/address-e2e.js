// Pay a payment link with "Send to an address" in XLM, then confirm like "I've paid".
// Usage: node address-e2e.js <linkId>
const { createRequire } = require("module");
const req = createRequire("C:/Users/NMIT/Desktop/slimepay-core/package.json");
const { Keypair, Horizon, TransactionBuilder, Operation, Asset, Networks, BASE_FEE } = req("@stellar/stellar-sdk");

const CORE = "https://server.slimepay.com";
const LINK = process.argv[2];
const horizon = new Horizon.Server("https://horizon-testnet.stellar.org");
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const log = (step, data) => console.log(new Date().toISOString(), step, typeof data === "string" ? data : JSON.stringify(data));
const call = async (path, init) => {
  const res = await fetch(`${CORE}${path}`, init);
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(`${path}: ${res.status} ${JSON.stringify(body)}`);
  return body;
};

(async () => {
  const kp = Keypair.random();
  await fetch(`https://friendbot.stellar.org/?addr=${kp.publicKey()}`).then((r) => { if (!r.ok) throw new Error("friendbot"); });
  log("wallet", kp.publicKey());

  const s = await call(`/api/merchant/payment-links/${LINK}/activate`, {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ customerEmail: "checkout-test@example.com" }),
  });
  const h = { "x-public-key": s.publicKey, "Content-Type": "application/json" };
  const sel = await call(`/api/merchant/checkout/sessions/${s.sessionId}/select-currency`, {
    method: "POST", headers: h, body: JSON.stringify({ currency: "XLM", network: "stellar" }),
  });
  log("selected", sel);

  // A fresh deposit address is not on the ledger yet, so the first payment creates it.
  const exists = await horizon.loadAccount(sel.depositAddress).then(() => true).catch(() => false);
  const src = await horizon.loadAccount(kp.publicKey());
  const op = exists
    ? Operation.payment({ destination: sel.depositAddress, asset: Asset.native(), amount: sel.expectedAmountCrypto })
    : Operation.createAccount({ destination: sel.depositAddress, startingBalance: sel.expectedAmountCrypto });
  const tx = new TransactionBuilder(src, { fee: BASE_FEE, networkPassphrase: Networks.TESTNET }).addOperation(op).setTimeout(120).build();
  tx.sign(kp);
  const sent = await horizon.submitTransaction(tx);
  log("paid", { hash: sent.hash, op: exists ? "payment" : "createAccount", amount: sel.expectedAmountCrypto });

  let res;
  for (let i = 0; i < 12; i++) {
    res = await call(`/api/merchant/checkout/sessions/${s.sessionId}/confirm-payment`, { method: "POST", headers: h, body: "{}" });
    log("confirm", { status: res.status, received: res.receivedAmountCrypto ?? res.received_amount_crypto });
    if (["paid", "completed", "confirmed", "settled", "overpaid", "underpaid"].includes(res.status)) break;
    await sleep(5000);
  }
  const final = await call(`/api/merchant/checkout/sessions/${s.sessionId}`, { headers: h });
  log("final", final);
})().catch((e) => { console.error("FAILED", e.message); process.exit(1); });
