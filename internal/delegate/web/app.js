"use strict";
const $ = (s) => document.querySelector(s);
const MAX_LOG_CHARS = 2_000_000;
let listTimer = null, source = null, tickTimer = null, current = null;

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function dur(secs) {
  secs = Math.max(0, Math.round(secs));
  if (secs < 60) return secs + "s";
  if (secs < 3600) return Math.floor(secs / 60) + "m " + (secs % 60) + "s";
  return Math.floor(secs / 3600) + "h " + Math.floor((secs % 3600) / 60) + "m";
}

function when(iso) {
  const d = new Date(iso), now = new Date();
  const t = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return d.toDateString() === now.toDateString() ? t : d.toLocaleDateString([], { month: "short", day: "numeric" }) + " " + t;
}

function metaParts(r) {
  const parts = [r.machine, r.harness || "command", "started " + when(r.started), dur(r.secs)];
  if (r.tokens) parts.push("tokens " + r.tokens);
  if (r.exit_code !== undefined && r.exit_code !== null && r.state !== "running") parts.push("exit " + r.exit_code);
  return parts;
}

function fillMeta(box, r) {
  box.replaceChildren();
  box.append(el("span", "badge s-" + r.state, r.state));
  for (const p of metaParts(r)) box.append(el("span", "", p));
  if (r.state === "running" && r.quiet_secs >= 120) box.append(el("span", "quiet", "quiet " + dur(r.quiet_secs)));
  if (r.error) box.append(el("span", "s-failed", r.error));
}

function stopAll() {
  clearInterval(listTimer); listTimer = null;
  clearInterval(tickTimer); tickTimer = null;
  if (source) { source.close(); source = null; }
}

async function loadList() {
  let data;
  try {
    const res = await fetch("api/runs?peers=1&limit=100", { cache: "no-store" });
    data = await res.json();
  } catch (e) { $("#peer-errors").hidden = false; $("#peer-errors").textContent = "Could not load runs: " + e; return; }
  $("#machine").textContent = data.machine || "";
  const errs = data.errors ? Object.entries(data.errors) : [];
  $("#peer-errors").hidden = errs.length === 0;
  $("#peer-errors").textContent = errs.map(([u, m]) => "Peer " + u + " unreachable: " + m).join(" · ");
  const ul = $("#runs");
  ul.replaceChildren();
  for (const r of data.runs) {
    const a = el("a");
    a.href = (r.base ? r.base + "/" : "") + "#/run/" + r.id;
    a.append(el("div", "title", r.title));
    const m = el("div", "meta"); fillMeta(m, r); a.append(m);
    const li = el("li"); li.append(a); ul.append(li);
  }
  $("#empty").hidden = data.runs.length > 0;
}

function showList() {
  stopAll();
  $("#run-view").hidden = true; $("#list-view").hidden = false;
  document.title = "Delegated runs";
  loadList();
  listTimer = setInterval(loadList, 5000);
}

function nearBottom() {
  return window.innerHeight + window.scrollY >= document.body.scrollHeight - 80;
}

function append(text) {
  const log = $("#log");
  const follow = $("#follow").checked && nearBottom();
  log.append(document.createTextNode(text));
  if (log.textContent.length > MAX_LOG_CHARS) {
    log.textContent = log.textContent.slice(-MAX_LOG_CHARS / 2);
    $("#skipped").hidden = false; $("#skipped").textContent = "Older output trimmed in this view; use Raw log for all of it.";
  }
  if (follow) window.scrollTo(0, document.body.scrollHeight);
}

function showRunHead(r) {
  current = r;
  $("#run-title").textContent = r.title;
  document.title = (r.state === "running" ? "● " : "") + r.title;
  fillMeta($("#run-meta"), r);
  $("#run-cmd").textContent = r.cwd + " $ " + (r.command || []).join(" ");
}

async function showRun(id) {
  stopAll();
  $("#list-view").hidden = true; $("#run-view").hidden = false;
  $("#log").textContent = ""; $("#skipped").hidden = true;
  $("#raw").href = "api/runs/" + id + "/log";
  try {
    const res = await fetch("api/runs/" + id, { cache: "no-store" });
    if (!res.ok) { $("#run-title").textContent = "Run not found on this machine"; return; }
    showRunHead(await res.json());
  } catch (e) { $("#run-title").textContent = "Could not load run: " + e; return; }

  source = new EventSource("api/runs/" + id + "/stream");
  source.addEventListener("chunk", (e) => {
    append(JSON.parse(e.data));
    if (current) current.quiet_secs = 0;
  });
  source.addEventListener("status", (e) => showRunHead(JSON.parse(e.data)));
  source.addEventListener("skipped", (e) => {
    $("#skipped").hidden = false;
    $("#skipped").textContent = "Showing the end of the log (first " + Math.round(Number(e.data) / 1024) + " KB skipped). Raw log has all of it.";
  });
  source.addEventListener("end", () => { source.close(); source = null; });
  // Keep the running duration and quiet time moving between status events.
  tickTimer = setInterval(() => {
    if (current && current.state === "running") {
      current.secs += 1; current.quiet_secs += 1;
      fillMeta($("#run-meta"), current);
    }
  }, 1000);
}

$("#wrap").addEventListener("change", (e) => $("#log").classList.toggle("wrap", e.target.checked));

function route() {
  const m = location.hash.match(/^#\/run\/([0-9a-z-]+)$/);
  if (m) showRun(m[1]); else showList();
}
window.addEventListener("hashchange", route);
route();
