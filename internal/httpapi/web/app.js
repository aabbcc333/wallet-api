"use strict";
(() => {
  const $ = id => document.getElementById(id);
  const state = { session: null, accounts: {}, balances: {}, ready: false, busy: false, lastWrite: null, history: [] };
  const money = new Intl.NumberFormat("en-IN", { style: "currency", currency: "INR" });
  const controlIDs = ["refresh", "direction", "transfer-amount", "transfer", "deposit-target", "deposit-amount", "deposit", "replay", "concurrent", "overdraft", "ownership"];
  const name = role => role[0].toUpperCase() + role.slice(1);
  const other = role => role === "alice" ? "bob" : "alice";
  const key = () => crypto.randomUUID();

  function message(text, kind = "") {
    $("message").textContent = text;
    $("message").className = "message" + (kind ? " " + kind : "");
  }

  function controls() {
    controlIDs.forEach(id => { $(id).disabled = state.busy || !state.ready; });
    $("replay").disabled ||= !state.lastWrite;
    $("start").disabled = state.busy;
    $("start").textContent = state.busy ? "Working…" : state.session ? "Reset demo ↻" : "Start demo →";
  }

  async function run(job) {
    if (state.busy) return;
    state.busy = true;
    controls();
    try { await job(); }
    catch (error) {
      message(error.name === "TimeoutError" || error.name === "TypeError"
        ? "The request could not complete. If you submitted a write, replay it to safely check its outcome."
        : error.message, "error");
    } finally { state.busy = false; controls(); }
  }

  function inspect(entry) {
    $("request-line").textContent = entry.method + " " + entry.path;
    $("request-actor").textContent = name(entry.role);
    $("request-key").textContent = entry.key || "Not required for reads";
    $("request-body").textContent = entry.body ? JSON.stringify(entry.body, null, 2) : "// No request body";
    $("response-body").textContent = JSON.stringify(entry.data, null, 2);
    $("response-latency").textContent = entry.ms + " ms";
    $("response-replayed").textContent = entry.replayed ? "Yes · no new effect" : "No";
    $("response-status").textContent = entry.status + (entry.status < 400 ? " OK" : " REFUSED");
    $("response-status").className = "response-status " + (entry.status < 400 ? "success" : "error");
  }

  function record(entry) {
    state.history.unshift(entry);
    state.history = state.history.slice(0, 6);
    inspect(entry);
    $("history").replaceChildren();
    for (const item of state.history) {
      const li = document.createElement("li"), button = document.createElement("button");
      const status = document.createElement("span"), path = document.createElement("span"), replay = document.createElement("span");
      status.textContent = item.status;
      status.className = "history-status" + (item.status >= 400 ? " error" : "");
      path.textContent = item.method + " " + item.path;
      replay.textContent = item.replayed ? "REPLAY" : item.ms + " ms";
      button.append(status, path, replay);
      button.addEventListener("click", () => inspect(item));
      li.append(button);
      $("history").append(li);
    }
  }

  async function fetchJSON(path, options) {
    const response = await fetch(path, { ...options, credentials: "omit", redirect: "error", cache: "no-store", signal: AbortSignal.timeout(12000) });
    const data = await response.json();
    return { response, data };
  }

  async function send(role, method, path, body, idempotencyKey, visible = true) {
    const client = state.session.clients.find(client => client.id === role);
    const headers = { Authorization: "Bearer " + client.token };
    if (body) headers["Content-Type"] = "application/json";
    if (idempotencyKey) headers["Idempotency-Key"] = idempotencyKey;
    const began = performance.now();
    const { response, data } = await fetchJSON(state.session.base_path + path, { method, headers, body: body ? JSON.stringify(body) : undefined });
    const entry = { role, method, path, body, key: idempotencyKey, status: response.status, data,
      replayed: response.headers.get("Idempotency-Replayed") === "true", ms: Math.round(performance.now() - began) };
    if (visible) record(entry);
    if (response.status === 410 || data.error?.code === "demo_limit") state.ready = false;
    return entry;
  }

  function requireOK(result) {
    if (result.status >= 400) throw new Error(result.data.error?.message || "The API refused this request. See the response for details.");
    return result.data;
  }

  async function balances(visible = false) {
    const results = await Promise.all(["alice", "bob"].map(async role => {
      const data = requireOK(await send(role, "GET", "/accounts/" + state.accounts[role] + "/balance", null, null, visible));
      if (!Number.isSafeInteger(data.balance_paise)) throw new Error("This balance exceeds the browser’s exact integer range. Reset the demo to continue.");
      return [role, data.balance_paise];
    }));
    for (const [role, balance] of results) {
      state.balances[role] = balance;
      $(role + "-balance").textContent = money.format(balance / 100);
      $(role + "-id").textContent = state.accounts[role];
    }
    $("total-balance").textContent = money.format((state.balances.alice + state.balances.bob) / 100);
  }

  function amount(id) {
    const value = $(id).value.trim();
    if (!/^\d+(\.\d{1,2})?$/.test(value)) throw new Error("Enter a positive amount with at most two decimal places.");
    const [whole, fraction = ""] = value.split(".");
    const paise = Number(whole) * 100 + Number(fraction.padEnd(2, "0"));
    if (!Number.isSafeInteger(paise) || paise <= 0 || paise > 100000000) throw new Error("Choose an amount between ₹0.01 and ₹10,00,000.00 for this demo.");
    return paise;
  }

  function transferBody(role, paise) {
    return { from_account_id: state.accounts[role], to_account_id: state.accounts[other(role)], amount_paise: paise };
  }

  async function write(role, path, body) {
    const request = { role, path, body, key: key() };
    state.lastWrite = request; // Retain the key even if the network response is lost.
    const result = await send(role, "POST", path, body, request.key);
    requireOK(result);
    await balances();
    message(path === "/transfers" ? "Transfer committed. Both balances updated atomically. Try replaying this request." : "Demo funds added. The deposit was authorized by your session’s cashier role.", "success");
  }

  $("start").addEventListener("click", () => run(async () => {
    message("Creating your isolated session and funding Alice’s wallet…");
    state.ready = false;
    if (state.session) {
      const { response, data } = await fetchJSON(state.session.base_path, { method: "DELETE", headers: { Authorization: "Bearer " + state.session.clients[0].token } });
      if (!response.ok && response.status !== 410) throw new Error(data.error?.message || "Could not reset the session.");
    }
    state.session = null;
    state.accounts = {}; state.balances = {}; state.lastWrite = null; state.history = [];
    ["alice", "bob", "total"].forEach(role => { $(role + "-balance").textContent = "—"; });
    ["alice", "bob"].forEach(role => { $(role + "-id").textContent = "Waiting for a session"; });
    $("session-status").textContent = "Starting…";
    const { response, data } = await fetchJSON("/demo/sessions", { method: "POST", headers: { "Content-Type": "application/json" }, body: "{}" });
    if (!response.ok) { $("session-status").textContent = "Try again shortly"; throw new Error(data.error?.message || "Could not start a session."); }
    state.session = data;
    $("session-status").textContent = "Session ends at " + new Date(data.expires_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
    for (const role of ["alice", "bob"]) state.accounts[role] = requireOK(await send(role, "POST", "/accounts", {}, key())).id;
    await write("cashier", "/accounts/" + state.accounts.alice + "/deposits", { amount_paise: 10000 });
    state.ready = true;
    message("You’re ready. Alice has ₹100.00 and Bob has ₹0.00. Transfer ₹25.00, then replay it to test idempotency.", "success");
  }));

  $("transfer-form").addEventListener("submit", event => {
    event.preventDefault();
    run(() => write($("direction").value, "/transfers", transferBody($("direction").value, amount("transfer-amount"))));
  });
  $("deposit-form").addEventListener("submit", event => {
    event.preventDefault();
    run(() => write("cashier", "/accounts/" + state.accounts[$("deposit-target").value] + "/deposits", { amount_paise: amount("deposit-amount") }));
  });
  $("refresh").addEventListener("click", () => run(async () => { await balances(true); message("Balances refreshed from the API.", "success"); }));
  $("replay").addEventListener("click", () => run(async () => {
    const previous = state.lastWrite;
    const result = await send(previous.role, "POST", previous.path, previous.body, previous.key);
    requireOK(result);
    await balances();
    message(result.replayed ? "Replay confirmed. The API returned the saved response; balances did not change again." : "Request committed. Its earlier attempt had not committed, so this is the first effect.", "success");
  }));
  $("overdraft").addEventListener("click", () => run(async () => {
    await balances();
    const role = $("direction").value;
    const result = await send(role, "POST", "/transfers", transferBody(role, state.balances[role] + 100), key());
    await balances();
    message(result.data.error?.code === "insufficient_funds" ? "Overdraft refused as expected. Neither balance changed." : "The API returned HTTP " + result.status + ". See the inspector for details.", result.data.error?.code === "insufficient_funds" ? "success" : "error");
  }));
  $("ownership").addEventListener("click", () => run(async () => {
    const result = await send("bob", "GET", "/accounts/" + state.accounts.alice + "/balance");
    message(result.status === 404 ? "Access refused as expected. Alice’s account is hidden from Bob (HTTP 404)." : "The API returned HTTP " + result.status + ". See the inspector for details.", result.status === 404 ? "success" : "error");
  }));
  $("concurrent").addEventListener("click", () => run(async () => {
    await balances();
    const role = $("direction").value;
    if (state.balances[role] < 100) throw new Error("Add at least ₹1.00 to the sender before trying concurrent retries.");
    const previous = { role, path: "/transfers", body: transferBody(role, 100), key: key() };
    state.lastWrite = previous;
    const results = await Promise.all(Array.from({ length: 4 }, () => send(role, "POST", previous.path, previous.body, previous.key)));
    await balances();
    results.forEach(requireOK);
    const replays = results.filter(result => result.replayed).length;
    const identical = results.every(result => JSON.stringify(result.data) === JSON.stringify(results[0].data));
    message(replays === 3 && identical ? "4 requests, 1 transfer, 3 replays. Exactly ₹1.00 moved, with the same operation returned every time." : "Concurrent requests finished. Inspect each response below.", replays === 3 && identical ? "success" : "error");
  }));
  setInterval(() => {
    if (state.ready && !state.busy && Date.now() >= new Date(state.session.expires_at).getTime()) {
      state.ready = false;
      message("Your demo session expired. Reset the demo to create fresh accounts.");
      $("session-status").textContent = "Session expired";
      controls();
    }
  }, 10000);
  controls();
})();
