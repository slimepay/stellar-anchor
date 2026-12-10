// Tranche 2 SEP-24 withdrawal with the SEP-38 quote step, against the live testnet anchor.
// Usage: node e2e.js <setup|start|fill|pay|wait> [amount]
// STATE_FILE holds the test wallet's secret and must live outside the repo.
const fs = require("fs");
const path = require("path");
const StellarSdk = require("@stellar/stellar-sdk");
const { Keypair, Horizon, TransactionBuilder, Networks, Operation, Asset, Memo, BASE_FEE } = StellarSdk;

const DIR = __dirname;
const STATE = process.env.STATE_FILE;
const FUNDER = path.join(DIR, "..", "tranche1", "wallet-state.json");
const LOG = path.join(DIR, "e2e-log.jsonl");
const ANCHOR = "https://anchor.slimepay.com";
const USDC = new Asset("USDC", "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5");
const horizon = new Horizon.Server("https://horizon-testnet.stellar.org");

if (!STATE) throw new Error("set STATE_FILE");

// The network here drops the odd request, so each call is tried a few times.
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
  JSON.parse(JSON.stringify(s ?? {}).replace(/"token":"[^"]+"/g, '"token":"<redacted>"').replace(/token=[A-Za-z0-9._-]+/g, "token=<redacted>"));

function log(step, data = {}) {
  const entry = { at: new Date().toISOString(), run: state.run, step, ...redact(data) };
  fs.appendFileSync(LOG, JSON.stringify(entry) + "\n");
  console.log(step, JSON.stringify(redact(data)).slice(0, 700));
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
  return t.json.token;
}

// A new wallet, funded with XLM by Friendbot and with USDC from the Tranche 1 test wallet.
async function setup(amount) {
  const kp = Keypair.random();
  state.secret = kp.secret();
  state.account = kp.publicKey();
  state.run = new Date().toISOString();
  save();
  log("wallet", { account: state.account });
  const fb = await fetch(`https://friendbot.stellar.org?addr=${state.account}`);
  log("friendbot", { status: fb.status });
  const trust = await submit(state.secret, [Operation.changeTrust({ asset: USDC })]);
  log("trustline", { hash: trust.hash });
  const funder = JSON.parse(fs.readFileSync(FUNDER, "utf8"));
  const fund = await submit(funder.secret, [Operation.payment({ destination: state.account, asset: USDC, amount })]);
  log("fund_usdc", { hash: fund.hash, from: funder.account, amount });
}

async function start(amount) {
  const token = await auth();
  const r = await http(
    "POST",
    `${ANCHOR}/sep24/transactions/withdraw/interactive`,
    { asset_code: "USDC", asset_issuer: USDC.getIssuer(), account: state.account, amount, lang: "en" },
    token
  );
  log("sep24.withdraw_interactive", { status: r.status, id: r.json.id, type: r.json.type });
  if (!r.json.url) throw new Error("no interactive url");
  Object.assign(state, { txId: r.json.id, amount, interactiveUrl: r.json.url, token });
  save();
}

// The interactive page as a person fills it: identity, bank and amount, then the quote.
async function fill() {
  const u = new URL(state.interactiveUrl);
  const base = { transaction_id: u.searchParams.get("transaction_id"), token: u.searchParams.get("token") };
  const post = async (step, form) => {
    const res = await fetch(`${u.origin}${u.pathname}`, {
      method: "POST",
      headers: { "content-type": "application/x-www-form-urlencoded" },
      body: new URLSearchParams({ ...base, ...form }).toString(),
    });
    const html = await res.text();
    log(step, { status: res.status, page: (html.match(/<h[12][^>]*>([^<]*)/) || [])[1] });
    return html;
  };
  await post("interactive.identity", {
    step: "identity", first_name: "John", last_name: "Doe", email_address: "john@example.com",
    birth_date: "1990-01-01", id_type: "bvn", id_number: "22222222222",
  });
  const quotePage = await post("interactive.withdraw", { amount: state.amount, bank_number: "000013", bank_account_number: "0123456789" });
  const quoteId = (quotePage.match(/name="quote_id" value="([^"]+)"/) || [])[1];
  log("interactive.quote_offered", { quote_id: quoteId });
  if (!quoteId) throw new Error("no quote offered");
  state.quoteId = quoteId;
  save();
  await post("interactive.accept", { step: "accept", quote_id: quoteId });
}

async function txStatus() {
  return http("GET", `${ANCHOR}/sep24/transaction?id=${state.txId}`, null, state.token);
}

async function pay() {
  const r = await txStatus();
  const t = r.json.transaction;
  log("sep24.transaction_before_payment", { status: r.status, transaction: t });
  if (t.status !== "pending_user_transfer_start") throw new Error(`status is ${t.status}, not pending_user_transfer_start`);
  const memoType = t.withdraw_memo_type;
  const memo =
    memoType === "id" ? Memo.id(t.withdraw_memo)
    : memoType === "hash" ? Memo.hash(Buffer.from(t.withdraw_memo, "base64").toString("hex"))
    : Memo.text(t.withdraw_memo);
  const res = await submit(state.secret, [Operation.payment({ destination: t.withdraw_anchor_account, asset: USDC, amount: t.amount_in })], memo);
  state.paymentHash = res.hash;
  save();
  log("stellar.payment", {
    hash: res.hash, to: t.withdraw_anchor_account, amount: t.amount_in, memo: t.withdraw_memo, memo_type: memoType,
    explorer: `https://stellar.expert/explorer/testnet/tx/${res.hash}`,
  });
}

async function wait() {
  const seen = new Set();
  for (let i = 0; i < 90; i++) {
    const r = await txStatus();
    if (r.status === 401 || r.status === 403) {
      state.token = await auth();
      save();
      continue;
    }
    const t = r.json.transaction || {};
    if (!seen.has(t.status)) {
      seen.add(t.status);
      log("sep24.status", { status: t.status, message: t.message });
    }
    if (["completed", "error", "refunded", "expired"].includes(t.status)) {
      log("sep24.final_transaction", { transaction: t });
      fs.writeFileSync(path.join(DIR, `transaction-${t.id}.json`), JSON.stringify(redact(t), null, 2) + "\n");
      return;
    }
    await new Promise((r) => setTimeout(r, 5000));
  }
  log("sep24.timeout", {});
}

const [cmd, arg] = process.argv.slice(2);
({ setup: () => setup(arg || "10"), start: () => start(arg || "5"), fill, pay, wait })[cmd]().catch((e) => {
  const codes = e?.response?.data?.extras?.result_codes;
  log("error", { step: cmd, message: codes ? JSON.stringify(codes) : e.message });
  process.exit(1);
});
