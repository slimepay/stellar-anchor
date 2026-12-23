// Tranche 2 SEP-31 payment from a sending partner, against the live testnet anchor,
// with the partner webhook registered first so its delivery record can be shown.
// Usage: node sep31-e2e.js <setup|webhook|customers|send|pay|wait|deliveries> [amount]
//
// STATE_FILE   the partner wallet and webhook secret, kept outside the repo.
// WEBHOOK_URL  the partner's HTTPS endpoint. A https://webhook.site/<uuid> URL also
//              lets the deliveries step fetch what arrived and check each signature.
// ADMIN_API_SECRET  optional. With it the deliveries step also reads the anchor's own
//              delivery record from /admin/webhooks/transactions/{id}/deliveries.
const fs = require("fs");
const path = require("path");
const crypto = require("crypto");
const StellarSdk = require("@stellar/stellar-sdk");
const { Keypair, Horizon, TransactionBuilder, Networks, Operation, Asset, Memo, BASE_FEE } = StellarSdk;

const DIR = __dirname;
const STATE = process.env.STATE_FILE;
const FUNDER = path.join(DIR, "..", "tranche1", "wallet-state.json");
const LOG = path.join(DIR, "sep31-log.jsonl");
const ANCHOR = "https://anchor.slimepay.com";
// Partner webhook registration and the admin API are served by the Business
// Server itself, not by SAP on the anchor domain.
const BUSINESS = process.env.BUSINESS_URL || "https://stellar-anchor-production.up.railway.app";
const USDC = new Asset("USDC", "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5");
const USDC_ID = `stellar:USDC:${USDC.getIssuer()}`;
const horizon = new Horizon.Server("https://horizon-testnet.stellar.org");

if (!STATE) throw new Error("set STATE_FILE");

const rawFetch = globalThis.fetch;
globalThis.fetch = async (...args) => {
  for (let k = 0; ; k++) {
    try {
      return await rawFetch(...args);
    } catch (e) {
      if (k >= 4) throw e;
      await new Promise((r) => setTimeout(r, 1500 * (k + 1)));
    }
  }
};
const state = fs.existsSync(STATE) ? JSON.parse(fs.readFileSync(STATE, "utf8")) : {};
const save = () => fs.writeFileSync(STATE, JSON.stringify(state, null, 2));
const redact = (s) =>
  JSON.parse(
    JSON.stringify(s ?? {})
      .replace(/"(token|secret)":"[^"]+"/g, '"$1":"<redacted>"')
      .replace(/"(id_number|bank_account_number)":"[^"]+"/g, '"$1":"<redacted>"')
  );

function log(step, data = {}) {
  const entry = { at: new Date().toISOString(), run: state.run, step, ...redact(data) };
  fs.appendFileSync(LOG, JSON.stringify(entry) + "\n");
  console.log(step, JSON.stringify(redact(data)).slice(0, 900));
}

async function http(method, url, body, token) {
  const res = await fetch(url, {
    method,
    headers: { "content-type": "application/json", ...(token ? { authorization: `Bearer ${token}` } : {}) },
    body: body ? JSON.stringify(body) : undefined,
  });
  const text = await res.text();
  let json;
  try {
    json = JSON.parse(text);
  } catch {
    json = { raw: text.slice(0, 500) };
  }
  return { status: res.status, json };
}

async function submit(secret, ops, memo) {
  const kp = Keypair.fromSecret(secret);
  const account = await horizon.loadAccount(kp.publicKey());
  const b = new TransactionBuilder(account, { fee: BASE_FEE, networkPassphrase: Networks.TESTNET }).setTimeout(120);
  ops.forEach((op) => b.addOperation(op));
  if (memo) b.addMemo(memo);
  const tx = b.build();
  tx.sign(kp);
  return horizon.submitTransaction(tx);
}

async function auth() {
  const kp = Keypair.fromSecret(state.secret);
  const c = await http("GET", `${ANCHOR}/auth?account=${kp.publicKey()}&home_domain=slimepay.com`);
  log("sep10.challenge", { status: c.status, network_passphrase: c.json.network_passphrase });
  const tx = TransactionBuilder.fromXDR(c.json.transaction, Networks.TESTNET);
  tx.sign(kp);
  const t = await http("POST", `${ANCHOR}/auth`, { transaction: tx.toXDR() });
  log("sep10.token", { status: t.status, token_received: Boolean(t.json.token) });
  if (!t.json.token) throw new Error("no SEP-10 token");
  state.token = t.json.token;
  save();
  return t.json.token;
}

// The partner's own Stellar account: XLM from Friendbot, USDC from the Tranche 1 test wallet.
async function setup(amount) {
  const kp = Keypair.random();
  Object.assign(state, { secret: kp.secret(), account: kp.publicKey(), run: new Date().toISOString() });
  save();
  log("partner_wallet", { account: state.account });
  const fb = await fetch(`https://friendbot.stellar.org?addr=${state.account}`);
  log("friendbot", { status: fb.status });
  const trust = await submit(state.secret, [Operation.changeTrust({ asset: USDC })]);
  log("trustline", { hash: trust.hash });
  const funder = JSON.parse(fs.readFileSync(FUNDER, "utf8"));
  const fund = await submit(funder.secret, [Operation.payment({ destination: state.account, asset: USDC, amount })]);
  log("fund_usdc", { hash: fund.hash, from: funder.account, amount });
}

async function webhook() {
  const url = process.env.WEBHOOK_URL;
  if (!url || !url.startsWith("https://")) throw new Error("set WEBHOOK_URL to an https:// endpoint");
  const token = await auth();
  const r = await http("POST", `${BUSINESS}/partner/webhook`, { url }, token);
  log("partner.webhook_registered", { status: r.status, partner_id: r.json.partner_id, account: r.json.account, url: r.json.url });
  if (!r.json.secret) throw new Error(`webhook registration failed: ${JSON.stringify(r.json)}`);
  Object.assign(state, { webhookUrl: url, webhookSecret: r.json.secret, partnerId: r.json.partner_id });
  save();
}

// Test identities only. The receiver is a sep31-receiver customer with a Nigerian bank account.
async function customers() {
  const token = state.token || (await auth());
  const sender = await http("PUT", `${ANCHOR}/sep12/customer`, {
    account: state.account, type: "sep31-sender", first_name: "Jane", last_name: "Sender", email_address: "jane.sender@example.com",
  }, token);
  log("sep12.sender", { status: sender.status, id: sender.json.id });
  const receiver = await http("PUT", `${ANCHOR}/sep12/customer`, {
    account: state.account, type: "sep31-receiver", first_name: "John", last_name: "Doe", birth_date: "1990-01-01",
    id_type: "bvn", id_number: "22222222222", bank_number: "000013", bank_account_number: "0123456789",
  }, token);
  log("sep12.receiver", { status: receiver.status, id: receiver.json.id });
  if (!sender.json.id || !receiver.json.id) throw new Error("customer registration failed");
  const check = await http("GET", `${ANCHOR}/sep12/customer?id=${receiver.json.id}&type=sep31-receiver`, null, token);
  log("sep12.receiver_status", { status: check.status, customer_status: check.json.status, message: check.json.message });
  Object.assign(state, { senderId: sender.json.id, receiverId: receiver.json.id });
  save();
}

async function send(amount) {
  const token = state.token || (await auth());
  const info = await http("GET", `${ANCHOR}/sep31/info`);
  log("sep31.info", { status: info.status, usdc: info.json.receive?.USDC });
  const q = await http("POST", `${ANCHOR}/sep38/quote`, {
    sell_asset: USDC_ID, buy_asset: "iso4217:NGN", sell_amount: amount, context: "sep31",
    buy_delivery_method: "bank_account", country_code: "NG",
  }, token);
  log("sep38.quote", { status: q.status, quote: q.json });
  if (!q.json.id) throw new Error(`no quote: ${JSON.stringify(q.json)}`);
  const r = await http("POST", `${ANCHOR}/sep31/transactions`, {
    amount, asset_code: "USDC", asset_issuer: USDC.getIssuer(), destination_asset: "iso4217:NGN",
    quote_id: q.json.id, sender_id: state.senderId, receiver_id: state.receiverId, funding_method: "bank_account",
    fields: { transaction: { purpose: "family support" } },
  }, token);
  log("sep31.transaction_created", { status: r.status, response: r.json });
  if (!r.json.id) throw new Error(`no transaction: ${JSON.stringify(r.json)}`);
  Object.assign(state, { txId: r.json.id, quoteId: q.json.id, amount });
  save();
}

async function getTx() {
  let r = await http("GET", `${ANCHOR}/sep31/transactions/${state.txId}`, null, state.token);
  if (r.status === 401 || r.status === 403) r = await http("GET", `${ANCHOR}/sep31/transactions/${state.txId}`, null, await auth());
  return r.json.transaction || {};
}

// The anchor asks for funds once the receiver passes KYC and the bank account resolves.
async function pay() {
  let t = {};
  for (let i = 0; i < 40; i++) {
    t = await getTx();
    if (t.status === "pending_sender" && t.stellar_account_id && t.stellar_memo) break;
    if (["error", "expired", "refunded"].includes(t.status)) throw new Error(`transaction is ${t.status}: ${t.message}`);
    await new Promise((r) => setTimeout(r, 5000));
  }
  log("sep31.transaction_before_payment", { transaction: t });
  if (t.status !== "pending_sender") throw new Error(`status is ${t.status}, not pending_sender`);
  const memo = t.stellar_memo_type === "id" ? Memo.id(t.stellar_memo)
    : t.stellar_memo_type === "hash" ? Memo.hash(Buffer.from(t.stellar_memo, "base64").toString("hex"))
    : Memo.text(t.stellar_memo);
  const res = await submit(state.secret, [Operation.payment({ destination: t.stellar_account_id, asset: USDC, amount: t.amount_in })], memo);
  state.paymentHash = res.hash;
  save();
  log("stellar.payment", {
    hash: res.hash, to: t.stellar_account_id, amount: t.amount_in, memo: t.stellar_memo, memo_type: t.stellar_memo_type,
    explorer: `https://stellar.expert/explorer/testnet/tx/${res.hash}`,
  });
}

async function wait() {
  const seen = new Set();
  for (let i = 0; i < 120; i++) {
    const t = await getTx();
    if (!seen.has(t.status)) {
      seen.add(t.status);
      log("sep31.status", { status: t.status, message: t.message });
    }
    if (["completed", "error", "refunded", "expired"].includes(t.status)) {
      log("sep31.final_transaction", { transaction: t });
      fs.writeFileSync(path.join(DIR, `sep31-transaction-${t.id}.json`), JSON.stringify(redact(t), null, 2) + "\n");
      return;
    }
    await new Promise((r) => setTimeout(r, 5000));
  }
  log("sep31.timeout", {});
}

function verify(secret, ts, sig, body) {
  const want = crypto.createHmac("sha256", secret).update(`${ts}.`).update(body).digest("hex");
  return Boolean(sig) && sig.length === want.length && crypto.timingSafeEqual(Buffer.from(sig), Buffer.from(want));
}

function adminToken(secret) {
  const b64 = (o) => Buffer.from(JSON.stringify(o)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const head = `${b64({ alg: "HS256", typ: "JWT" })}.${b64({ sub: "sep31-evidence", aud: "admin_api", iat: now, exp: now + 300 })}`;
  return `${head}.${crypto.createHmac("sha256", secret).update(head).digest("base64url")}`;
}

// What the partner received, with each signature checked, and the anchor's own record of each attempt.
async function deliveries() {
  const out = { transaction_id: state.txId, partner_id: state.partnerId, received: [], anchor_record: null };
  const site = (state.webhookUrl || "").match(/^https:\/\/webhook\.site\/([0-9a-f-]{36})/);
  if (site) {
    const r = await http("GET", `https://webhook.site/token/${site[1]}/requests?sorting=oldest&per_page=50`);
    for (const req of r.json.data || []) {
      const h = (k) => (req.headers?.[k] || [])[0];
      let body;
      try {
        body = JSON.parse(req.content);
      } catch {
        continue;
      }
      if (body?.data?.transaction_id !== state.txId) continue;
      out.received.push({
        received_at: req.created_at, event_id: body.id, type: body.type, status: body.data.status,
        signature_valid: verify(state.webhookSecret, h("x-webhook-timestamp"), h("x-webhook-signature"), req.content),
        body,
      });
    }
    log("webhook.received", { count: out.received.length, events: out.received.map((e) => [e.type, e.signature_valid]) });
  }
  if (process.env.ADMIN_API_SECRET) {
    const r = await http("GET", `${BUSINESS}/admin/webhooks/transactions/${state.txId}/deliveries`, null, adminToken(process.env.ADMIN_API_SECRET));
    out.anchor_record = r.json;
    log("webhook.anchor_record", { status: r.status, deliveries: (r.json.deliveries || []).map((d) => [d.event_id, d.status, d.last_status, d.attempts]) });
  }
  fs.writeFileSync(path.join(DIR, `sep31-webhook-deliveries-${state.txId}.json`), JSON.stringify(redact(out), null, 2) + "\n");
}

const [cmd, arg] = process.argv.slice(2);
const steps = { setup: () => setup(arg || "10"), webhook, customers, send: () => send(arg || "5"), pay, wait, deliveries };
if (!steps[cmd]) throw new Error(`step must be one of ${Object.keys(steps).join(", ")}`);
steps[cmd]().catch((e) => {
  const codes = e?.response?.data?.extras?.result_codes;
  log("error", { step: cmd, message: codes ? JSON.stringify(codes) : e.message });
  process.exit(1);
});
