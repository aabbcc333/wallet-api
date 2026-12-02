// Exercise the shipped frontend's event handlers against the real HTTP API.
// This minimal DOM harness is not a browser layout or accessibility audit.
import assert from "node:assert/strict";
import vm from "node:vm";
import { webcrypto } from "node:crypto";

const base = new URL(process.env.WALLET_PLAYGROUND_URL || "http://127.0.0.1:18081");
assert(base.protocol === "https:" || (base.protocol === "http:" && ["127.0.0.1", "localhost", "[::1]"].includes(base.hostname)), "Use HTTPS or a loopback URL");
let session;
const fetchAPI = async (path, options) => {
  const response = await fetch(new URL(path, base), { ...options, redirect: "error", signal: AbortSignal.timeout(15000) });
  if (path === "/demo/sessions" && response.ok) session = await response.clone().json();
  return response;
};
class Element {
  constructor() { this.listeners = new Map(); this.children = []; this.textContent = ""; this.disabled = false; this.value = ""; }
  addEventListener(event, handler) { this.listeners.set(event, handler); }
  append(...nodes) { this.children.push(...nodes); }
  replaceChildren(...nodes) { this.children = nodes; }
}
const htmlResponse = await fetchAPI("/");
assert.equal(htmlResponse.status, 200);
assert.match(htmlResponse.headers.get("content-type"), /text\/html/);
assert.match(htmlResponse.headers.get("content-security-policy"), /script-src 'self'/);
const html = await htmlResponse.text();
const elements = new Map();
for (const match of html.matchAll(/<(\w+)\b([^>]*\bid="([^"]+)"[^>]*)>/g)) {
  const el = new Element();
  el.disabled = /\bdisabled\b/.test(match[2]);
  el.value = /\bvalue="([^"]*)"/.exec(match[2])?.[1] || "";
  if (match[1] === "select") el.value = /<option value="([^"]+)"/.exec(html.slice(match.index + match[0].length))?.[1] || "";
  assert(!elements.has(match[3]), "Duplicate HTML id");
  elements.set(match[3], el);
}
const get = id => { assert(elements.has(id), "Missing HTML element: " + id); return elements.get(id); };
const css = await fetchAPI("/app.css");
assert.equal(css.status, 200);
assert.match(css.headers.get("content-type"), /text\/css/);
const js = await fetchAPI("/app.js");
assert.equal(js.status, 200);
vm.runInNewContext(await js.text(), {
  document: { getElementById: get, createElement: () => new Element() },
  fetch: fetchAPI, crypto: webcrypto, performance, AbortSignal, Intl, Date,
  setInterval: () => 0,
});
const action = async (id, event = "click") => {
  assert(!get(id).disabled, id + " should be enabled");
  const callback = get(id).listeners.get(event);
  assert(callback, "Missing event handler: " + id);
  const result = callback({ preventDefault() {} });
  await result;
  const deadline = Date.now() + 15000;
  while (get("start").disabled) {
    assert(Date.now() < deadline, "Frontend action timed out: " + id);
    await new Promise(resolve => setTimeout(resolve, 10));
  }
};
const money = new Intl.NumberFormat("en-IN", { style: "currency", currency: "INR" });
const balances = (alice, bob) => {
  assert.equal(get("alice-balance").textContent, money.format(alice / 100));
  assert.equal(get("bob-balance").textContent, money.format(bob / 100));
  assert.equal(get("total-balance").textContent, money.format((alice + bob) / 100));
};
try {
  assert(get("transfer").disabled);
  await action("start"); balances(10000, 0);
  await action("transfer-form", "submit"); balances(7500, 2500);
  const originalKey = get("request-key").textContent;
  await action("replay"); balances(7500, 2500);
  assert.equal(get("request-key").textContent, originalKey);
  assert.match(get("response-replayed").textContent, /^Yes/);
  await action("concurrent"); balances(7400, 2600);
  assert.match(get("message").textContent, /4 requests, 1 transfer, 3 replays/);
  await action("overdraft"); balances(7400, 2600);
  assert.match(get("response-status").textContent, /^409/);
  assert.match(get("message").textContent, /Overdraft refused/);
  await action("ownership");
  assert.match(get("response-status").textContent, /^404/);
  assert.match(get("message").textContent, /hidden from Bob/);
  await action("deposit-form", "submit"); balances(17400, 2600);
  get("direction").value = "bob";
  get("transfer-amount").value = "12.34";
  await action("transfer-form", "submit"); balances(18634, 1366);
  get("deposit-target").value = "bob";
  get("deposit-amount").value = "0.01";
  await action("deposit-form", "submit"); balances(18634, 1367);
  get("transfer-amount").value = "1.001";
  await action("transfer-form", "submit"); balances(18634, 1367);
  assert.match(get("message").textContent, /at most two decimal places/);
  await action("refresh"); balances(18634, 1367);
  await action("start"); balances(10000, 0);
  assert.equal(get("history").children.length, 3);
  console.log("PASS: public HTML/assets, startup, deposit, transfer, replay, concurrent retries, overdraft, ownership, decimal validation, refresh and reset.");
} finally {
  if (session) {
    const ended = await fetchAPI(session.base_path, { method: "DELETE", headers: { Authorization: "Bearer " + session.clients[0].token } });
    assert.equal(ended.status, 200, "Could not clean up smoke-test session");
  }
}
