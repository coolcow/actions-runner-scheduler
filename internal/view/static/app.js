"use strict";
const $ = (id) => document.getElementById(id);
function el(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "class") e.className = v; else if (k === "style") e.style.cssText = v; else e.setAttribute(k, v);
  }
  for (const k of kids.flat()) if (k != null) e.append(k instanceof Node ? k : String(k));
  if (tag === "table") labelCells(e);
  return e;
}
// labelCells gives every cell the name of its column, so a narrow screen can show each row as a
// small block of "name value" lines instead of a table squeezed into the width.
function labelCells(t) {
  const names = [...t.querySelectorAll("thead th")].map((th) => th.textContent);
  if (!names.length) return;
  t.classList.add("st");
  for (const tr of t.querySelectorAll("tbody tr")) [...tr.children].forEach((td, i) => { if (names[i]) td.dataset.label = names[i]; });
}
const fmtTime = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit", second: "2-digit" });
const fmtHM = new Intl.DateTimeFormat(undefined, { hour: "2-digit", minute: "2-digit" });
const fmtWD = new Intl.DateTimeFormat(undefined, { weekday: "short", hour: "2-digit", minute: "2-digit" });
// fmtDay shows a time within the next day as a clock time, a later one with its weekday.
const fmtDay = (t) => { const d = new Date(t); return (d - Date.now() < 20 * 3600e3 ? fmtHM : fmtWD).format(d); };
function dur(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 60) return s + " s";
  const m = Math.floor(s / 60);
  if (m < 60) return m + " min";
  return Math.floor(m / 60) + " h " + (m % 60) + " min";
}
const gb = (mb) => (mb / 1024).toLocaleString(undefined, { maximumFractionDigits: 1 }) + " GB";
function runLink(job) {
  if (!job) return "–";
  const name = job.name || "Job";
  if (job.repo && job.runId) return el("a", { href: "https://github.com/" + job.repo + "/actions/runs/" + job.runId, target: "_blank", rel: "noopener" }, name);
  return name;
}
// The full owner/repo, linked to the repository; anything that is not owner/repo stays plain text.
function repoLink(repo) {
  if (!repo) return "–";
  if (!/^[\w.-]+\/[\w.-]+$/.test(repo)) return repo;
  return el("a", { href: "https://github.com/" + repo, target: "_blank", rel: "noopener" }, repo);
}
// Why the waiting jobs of class c get no runner now.
function reason(c) {
  const h = c.hold;
  if (!h) return "";
  switch (h.reason) {
    case "budget": return "Budget full: needs " + h.need.cpu + " CPU / " + gb(h.need.memoryMB) + ", free " + Math.max(0, h.free.cpu) + " CPU / " + gb(Math.max(0, h.free.memoryMB));
    case "reserved": return "Waits behind " + h.blocker + ": budget that frees up is reserved for it";
    case "max": return "Class runs its maximum number of runners";
    case "exclusive": return h.blocker + " is exclusive, other classes pause";
    case "backoff": return "Pausing after " + (c.failures > 0 ? c.failures + " failed runner start" + (c.failures === 1 ? "" : "s") : "failed runner starts") +
      (c.retryAt ? ", next try " + fmtHM.format(new Date(c.retryAt)) : "");
    case "paused": return "Paused by an override: no new runners here";
    default: return h.reason;
  }
}
function eventText(e) {
  switch (e.kind) {
    case "start": return e.reason === "warm" ? e.count + " warm runner(s) started, ready for jobs to come" : e.count + " runner(s) started";
    case "retire": return e.count + " idle runner(s) gave way – " + ({ room: "room for " + e.blocker, exclusive: e.blocker + " exclusive", budget: "budget shrank" }[e.reason] || e.reason);
    case "hold": return e.count + " waiting – " + ({ budget: "budget full", reserved: "behind " + e.blocker, max: "maximum reached",
      exclusive: e.blocker + " exclusive", backoff: "backing off", paused: "paused" }[e.reason] || e.reason);
    case "backoff": return (e.reason === "start" ? "Runner could not be started" : "Runner exited without a job") + ", the class pauses (failure " + e.count + ")";
    case "job-gone": return el("span", {}, "Job left before it had a runner (cancelled, or GitHub assigns it anew): ", runLink(e.job));
    case "job-start": return el("span", {}, "Job started: ", runLink(e.job));
    case "job-finish": return el("span", {}, "Job finished: ", runLink(e.job));
    case "override": return "Override “" + e.reason + "” " + (e.result === "on" ? "in force" : "ended");
    case "oom": return el("span", {}, "Out of memory: the kernel killed " + e.count + " process" + (e.count === 1 ? "" : "es") + (e.job ? " of " : ""), e.job ? runLink(e.job) : "");
    default: return e.kind;
  }
}
const kindLabel = { "start": "Start", "retire": "Freed", "hold": "Hold", "backoff": "Backoff", "job-start": "Job", "job-finish": "Done", "job-gone": "Gone", "override": "Override", "oom": "Memory" };
// A finished job is labelled with its result; GitHub reports it in varying case and spelling.
function jobResult(e) {
  const r = String(e.result || "").toLowerCase();
  return { succeeded: "Succeeded", success: "Succeeded", failed: "Failed", failure: "Failed", canceled: "Cancelled", cancelled: "Cancelled" }[r] || "Done";
}
const eventLabel = (e) => e.kind === "job-finish" ? jobResult(e) : kindLabel[e.kind] || e.kind;
function prioText(c) {
  const eff = c.hold ? c.hold.effective : c.priority;
  const base = c.configuredPriority != null ? c.configuredPriority : c.priority;
  let t = String(eff);
  if (eff !== base) t += " (configured " + base + ")";
  if (c.overrides && c.overrides.length) t += " · override";
  return t;
}
// differs: the host runs another scheduler than the one this page was built with.
function differs(st, o) {
  return !!o.schedulerVersion && (st.schedulerVersion || st.version) !== o.schedulerVersion;
}
// ahead: the host compared its build with this page's and found the page's older (or on another
// branch): an update would take it back, which it refuses.
function ahead(st, o) {
  const c = st.update && st.update.compared;
  return differs(st, o) && !!c && c.version === o.version && !c.newer;
}
// behind: the host needs this page's scheduler; also when it has not compared (yet), or cannot.
function behind(st, o) { return differs(st, o) && !ahead(st, o); }
// The host's version; amber only when its scheduler is older than the one this page was built
// with, not when only the page itself is newer.
function versionTag(st, o) {
  const stale = behind(st, o);
  const title = stale ? "scheduler differs from this page's (" + o.schedulerVersion + "): update this host"
    : ahead(st, o) ? "this host runs a newer scheduler than this page (" + o.version + ")"
    : st.version === o.version ? "same version as this page" : "scheduler up to date; only the overview page changed since";
  return el("span", { class: "small", title, style: stale ? "color:var(--warn)" : "" }, " · " + st.version + (stale ? " · update" : ""));
}
// Updates of a host (README.md "Updates"): what the last one did, and the Update button when the
// page allows it (updates in view.json), the host can update itself and runs another scheduler.
function updateLine(h, o) {
  const st = h.state, u = st && st.update;
  if (!u) return "";
  const stale = behind(st, o);
  if (u.state === "running") return el("div", { class: "small upd" }, "updating to " + u.target + " …");
  if (h.updateRequested) return el("div", { class: "small upd" }, "update requested, waiting for the host");
  const parts = [];
  if (u.state === "failed" && stale) parts.push(el("span", { style: "color:var(--warn)", title: u.message || "" }, "update to " + u.target + " failed: " + (u.message || "unknown error")));
  if (o.updates && stale && h.status === "ok") {
    const b = el("button", { type: "button", title: "bring the scheduler to " + o.version + " (the image, or arsch.exe on a Windows node) and restart it; running jobs keep running" }, "Update to " + o.version);
    // The button sits inside a node's row, which is a link to the node's page: the click
    // starts the update and stays on the page.
    b.onclick = async (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      b.disabled = true;
      try {
        const r = await fetch("api/hosts/" + encodeURIComponent(h.name) + "/update", { method: "POST", headers: { "X-Requested-By": "overview" } });
        if (!r.ok) throw new Error((await r.text()).trim() || "HTTP " + r.status);
        refresh();
      } catch (err) { b.disabled = false; b.title = "failed: " + err.message; b.textContent = "Update failed, retry"; }
    };
    parts.push(b);
  }
  if (u.auto && stale && !parts.length) parts.push("updates itself to " + o.version);
  return parts.length ? el("div", { class: "small upd" }, ...parts.flatMap((p, i) => i ? [" ", p] : [p])) : "";
}
// What a runner uses against its limits; amber at the memory limit, where it is slowed down.
function usageCell(u) {
  if (!u) return el("span", { class: "small" }, "–");
  const cores = (u.cpuPercent / 100).toLocaleString(undefined, { maximumFractionDigits: 1 });
  const atLimit = u.throttled || (u.memoryLimitMB > 0 && u.memoryMB >= 0.9 * u.memoryLimitMB);
  return el("span", { class: "num" },
    el("span", { title: "CPU in cores against the quota" }, "CPU " + cores + " / " + u.cpus),
    " · ",
    el("span", { style: atLimit ? "color:var(--warn)" : "",
      title: u.throttled ? "at its memory limit: slowed down by reclaim (" + u.memoryMaxEvents + " times since start)" : "memory against the limit" },
      "RAM " + gb(u.memoryMB).replace(" GB", "") + " / " + (u.memoryLimitMB > 0 ? gb(u.memoryLimitMB) : "–") + (u.throttled ? " · at limit" : "")));
}
// The lens: the nodes the job flow counts, chosen above it and kept in this browser. Empty: all
// nodes.
const lens = new Set();
try { for (const n of JSON.parse(localStorage.getItem("overview.lens") || "[]")) lens.add(n); } catch (_) { /* no storage */ }
const inLens = (name) => !lens.size || lens.has(name);
function setLens(names, all) {
  lens.clear();
  for (const n of names) if (all.includes(n)) lens.add(n);
  if (lens.size === all.length) lens.clear();
  try { localStorage.setItem("overview.lens", JSON.stringify([...lens])); } catch (_) { /* not kept */ }
  render(last);
}
const clsTag = (name) => el("span", { class: "cls" }, name);
// Classes that do not reach GitHub get no job: a red line per class, once the connection is
// down for longer than a reconnect takes or GitHub named a cause.
// offlineClasses are a host's classes without a session with GitHub, grouped by reason. A class
// that has been connecting for less than two minutes without an error is left out: that is a
// scheduler that just started, not a fault.
function offlineClasses(h, now) {
  const groups = new Map();
  for (const c of (h.state && h.state.classes) || []) {
    const off = c.offline;
    if (!off) continue;
    const ms = now - new Date(off.since).getTime();
    if (!off.reason && ms < 2 * 60e3) continue;
    const g = groups.get(off.reason || "") || { reason: off.reason || "", ms: 0, names: [] };
    g.names.push(c.name);
    g.ms = Math.max(g.ms, ms);
    groups.set(g.reason, g);
  }
  return [...groups.values()];
}
const classList = (names) => names.length > 3 ? names.length + " classes" : names.join(", ");
function offlineLines(hosts, now) {
  const out = [];
  for (const h of hosts) for (const g of offlineClasses(h, now))
    out.push(el("div", { class: "alert full", title: g.names.join(", ") }, (hosts.length > 1 ? h.name + " · " : "") + classList(g.names) +
      ": no connection to GitHub for " + dur(g.ms) + (g.reason ? " – " + g.reason : "") + ". No job arrives for " + (g.names.length > 1 ? "them." : "this class.")));
  return out;
}
// hostPhase is a passing state worth a quiet note: an update under way, or a scheduler that just
// started and is still signing in to GitHub.
function hostPhase(h, now) {
  const st = h.state;
  if (!st || h.status !== "ok") return "";
  if (st.update && st.update.state === "running") return "updating to " + st.update.target + " …";
  const fresh = (st.classes || []).filter((c) => c.offline && !c.offline.reason && now - new Date(c.offline.since).getTime() < 2 * 60e3);
  return fresh.length ? "starting · connecting to GitHub (" + classList(fresh.map((c) => c.name)) + ")" : "";
}
const one = (v) => v.toLocaleString(undefined, { maximumFractionDigits: 1 });
// hostLook is the colour and text of a host's status.
function hostLook(h, now) {
  const since = dur(now - new Date(h.lastSeen).getTime());
  return {
    ok: ["var(--ok)", "active"],
    left: ["var(--muted)", "signed off " + since + " ago"],
    off: ["var(--muted)", "off · last seen " + since + " ago"],
    lost: ["var(--bad)", "no report for " + since],
  }[h.status] || ["var(--muted)", h.status];
}
const dot = (color) => el("i", { class: "dot", style: "background:" + color });
// A node has no page of its own: its link opens the job flow with only that node chosen.
const hostHref = (name) => "#flow/" + encodeURIComponent(name);
// What the runners of the given hosts reserve and use, added up; use is null while runners
// exist but none reports a measurement yet.
function sumLoad(hosts) {
  const t = { cpus: 0, memoryMB: 0, budget: { cpu: 0, memoryMB: 0 }, used: { cpu: 0, memoryMB: 0 }, ext: { cpu: 0, memoryMB: 0 },
    cpuUse: null, memUse: null, list: [], gpus: [], classes: 0, runners: 0, running: 0, waiting: 0 };
  for (const h of hosts) {
    const st = h.state, cap = st.capacity || {};
    t.cpus += cap.cpus || 0; t.memoryMB += cap.memoryMB || 0;
    t.budget.cpu += st.budget.cpu; t.budget.memoryMB += st.budget.memoryMB;
    t.used.cpu += st.used.cpu; t.used.memoryMB += st.used.memoryMB;
    if (st.external) { t.ext.cpu += st.external.cpu; t.ext.memoryMB += st.external.memoryMB; }
    for (const g of cap.gpus || []) t.gpus.push(hosts.length > 1 ? g + " (" + h.name + ")" : g);
    t.classes += (st.classes || []).length;
    for (const c of st.classes || []) {
      t.runners += c.runners || 0; t.running += c.busy || 0; t.waiting += c.waiting || 0;
      for (const r of c.runnerList || []) {
        t.list.push({ cls: c.name, repo: c.repo, r });
        if (r.usage) { t.cpuUse = (t.cpuUse || 0) + r.usage.cpuPercent / 100; t.memUse = (t.memUse || 0) + r.usage.memoryMB; }
      }
    }
  }
  if (t.cpuUse == null && t.list.length === 0) t.cpuUse = t.memUse = 0;
  return t;
}
const gbs = (v) => one(v / 1024);
function hostMeta(h, o) {
  const st = h.state;
  if (!st) return [];
  const cap = st.capacity || {};
  return [(st.lifetime === "temporary" ? "temporary" : "permanent") + " · " + (cap.cpus || 0) + " cores · " + gb(cap.memoryMB || 0),
    speedTag(st, o), st.version ? versionTag(st, o) : ""];
}
// speedOf: the node's measured speed of one core against the mean of the nodes that measured
// theirs, which is what the coordinator goes by; null while not measured.
function speedOf(st, o) {
  const sp = st.speed;
  if (!sp || !sp.score) return null;
  const all = ((o && o.hosts) || []).map((x) => x.state && x.state.speed && x.state.speed.score).filter((v) => v > 0);
  return sp.score / (all.length ? all.reduce((a, b) => a + b, 0) / all.length : sp.score);
}
const fmtX = (v) => v.toFixed(2).replace(/\.?0+$/, "") + "×";
// speedTag: the speed beside the node's cores; the CPU's name and clock only in the tooltip.
function speedTag(st, o) {
  const cap = st.capacity || {};
  const info = [cap.cpuModel, cap.cpuMHz ? (cap.cpuMHz / 1000).toFixed(1) + " GHz" : ""].filter(Boolean).join(", ");
  const rel = speedOf(st, o);
  if (rel == null) return info ? el("span", { title: info + ". Speed not measured yet: the node measures it when it is quiet." }, " · speed not measured") : "";
  return el("span", { title: "One core is " + fmtX(rel) + " as fast as on the average node (" + one(st.speed.score) + " MB/s compressed, measured " +
    fmtWD.format(new Date(st.speed.measuredAt)) + ")." + (info ? " " + info + "." : "") + " The coordinator prefers faster nodes when several could start a job." },
  " · " + fmtX(rel) + " avg speed");
}
// The node's own Actions cache (docs/actions-cache.md): bytes in GB, as the limit is set.
const gbBytes = (v) => (v / 1e9).toLocaleString(undefined, { maximumFractionDigits: v < 10e9 ? 1 : 0 });
// cacheBar: what the cache holds of its limit, on the node card.
function cacheBar(ac) {
  const pct = ac.maxBytes > 0 ? Math.min(100, Math.round(ac.usedBytes / ac.maxBytes * 100)) : 0;
  return el("div", { class: "mm", title: "Actions cache on the node: held / limit" + (ac.freeBytes != null ? "; " + gbBytes(ac.freeBytes) + " GB free on its disk" : "") },
    el("span", {}, "Cache ", el("b", {}, gbBytes(ac.usedBytes)), " of " + gbBytes(ac.maxBytes) + " GB"),
    el("div", { class: "bar-m" }, el("i", { style: "width:" + pct + "%;background:var(--disk)" })));
}
// cacheCard: the node's Actions cache in numbers, on the node's page.
function cacheCard(h) {
  const ac = h.state && h.state.actionsCache;
  if (!ac) return "";
  const uses = (h.state.classes || []).filter((c) => c.actionsCache).map((c) => c.name);
  const sub = el("span", {}, ac.error ? el("span", { class: "bad" }, "Off: " + ac.error + ". Jobs use GitHub's cache.") :
    (uses.length ? "Used by " + classList(uses) + ". " : "No class uses it yet: set actionsCache on a class. ") +
    "Never more than the limit, and at least " + gbBytes(ac.minFreeBytes) + " GB stay free on the disk; the least recently used archives go first. ",
  el("a", { href: ownSource + "/blob/main/docs/actions-cache.md", target: "_blank", rel: "noopener" }, "how it works"));
  if (ac.error) return card("Actions cache on " + h.name, sub);
  const asked = ac.hits + ac.misses;
  return card("Actions cache on " + h.name, sub,
    el("div", { class: "cachek" },
      el("div", {}, el("div", { class: "l" }, "Held"), el("div", { class: "v" }, gbBytes(ac.usedBytes), el("small", {}, " / " + gbBytes(ac.maxBytes) + " GB")),
        el("div", { class: "bar-m" }, el("i", { style: "width:" + (ac.maxBytes > 0 ? Math.min(100, Math.round(ac.usedBytes / ac.maxBytes * 100)) : 0) + "%;background:var(--disk)" }))),
      el("div", {}, el("div", { class: "l" }, "Archives"), el("div", { class: "v" }, String(ac.entries)), el("div", { class: "s" }, ac.repositories + (ac.repositories === 1 ? " repository" : " repositories"))),
      el("div", { title: "since the scheduler started" }, el("div", { class: "l" }, "Found"), el("div", { class: "v" }, asked ? Math.round(ac.hits / asked * 100) + " %" : "–"),
        el("div", { class: "s" }, asked ? ac.hits + " of " + asked + " restores" : "no restore yet")),
      el("div", { title: "since the scheduler started" }, el("div", { class: "l" }, "Saved"), el("div", { class: "v" }, String(ac.saves)),
        el("div", { class: "s" + (ac.refused ? " warn" : "") }, ac.evictions + " removed" + (ac.refused ? " · " + ac.refused + " refused for room" : ""))),
      ac.freeBytes != null ? el("div", {}, el("div", { class: "l" }, "Disk free"), el("div", { class: "v" + (ac.freeBytes < ac.minFreeBytes ? " warn" : "") }, gbBytes(ac.freeBytes), el("small", {}, " GB")),
        el("div", { class: "s" }, "keeps " + gbBytes(ac.minFreeBytes) + " GB free")) : ""));
}
// imageCard: the node's image cache for the Docker daemons of its jobs, on the node's page.
function imageCard(h) {
  const ic = h.state && h.state.imageCache;
  if (!ic) return "";
  const uses = (h.state.classes || []).filter((c) => c.docker).map((c) => c.name);
  const sub = el("span", {}, ic.error ? el("span", { class: "bad" }, "Off: " + ic.error + ". Jobs pull from Docker Hub.") :
    (uses.length ? "Docker Hub images for the Docker daemons of " + classList(uses) + ". " : "No class has a Docker daemon of its own (runner.docker), so nothing pulls through it yet. ") +
    "Never more than the limit, and at least " + gbBytes(ic.minFreeBytes) + " GB stay free on the disk; the least recently pulled layers go first. ",
  el("a", { href: ownSource + "/blob/main/docs/configuration.md#image-cache", target: "_blank", rel: "noopener" }, "how it works"));
  if (ic.error) return card("Image cache on " + h.name, sub);
  const asked = ic.hits + ic.misses;
  return card("Image cache on " + h.name, sub,
    el("div", { class: "cachek" },
      el("div", {}, el("div", { class: "l" }, "Held"), el("div", { class: "v" }, gbBytes(ic.usedBytes), el("small", {}, " / " + gbBytes(ic.maxBytes) + " GB")),
        el("div", { class: "bar-m" }, el("i", { style: "width:" + (ic.maxBytes > 0 ? Math.min(100, Math.round(ic.usedBytes / ic.maxBytes * 100)) : 0) + "%;background:var(--disk)" }))),
      el("div", {}, el("div", { class: "l" }, "Layers"), el("div", { class: "v" }, String(ic.items)), el("div", { class: "s" }, "and manifests")),
      el("div", { title: "since the scheduler started" }, el("div", { class: "l" }, "From the node"), el("div", { class: "v" }, asked ? Math.round(ic.hits / asked * 100) + " %" : "–"),
        el("div", { class: "s" }, asked ? gbBytes(ic.servedBytes) + " GB not downloaded" : "no pull yet")),
      el("div", { title: "since the scheduler started" }, el("div", { class: "l" }, "Kept"), el("div", { class: "v" }, String(ic.saves)),
        el("div", { class: "s" + (ic.refused ? " warn" : "") }, ic.evictions + " removed" + (ic.refused ? " · " + ic.refused + " not kept for room" : ""))),
      ic.freeBytes != null ? el("div", {}, el("div", { class: "l" }, "Disk free"), el("div", { class: "v" + (ic.freeBytes < ic.minFreeBytes ? " warn" : "") }, gbBytes(ic.freeBytes), el("small", {}, " GB")),
        el("div", { class: "s" }, "keeps " + gbBytes(ic.minFreeBytes) + " GB free")) : ""));
}
// The node's disk guard (docs/disk-guard.md): the disk of Docker's data and its cleanups.
const diskLow = (dk) => dk && !dk.error && dk.freeBytes < dk.minFreeBytes;
const stepNames = { "leftovers": "leftovers", "build-cache": "build cache", "images": "unused images", "actions-cache": "caches" };
// diskCard: free space and the last cleanup, on the node's page.
function diskCard(h) {
  const dk = h.state && h.state.disk;
  if (!dk) return "";
  const how = el("a", { href: ownSource + "/blob/main/docs/disk-guard.md", target: "_blank", rel: "noopener" }, "how it works");
  if (dk.error) return card("Disk of " + h.name, el("span", {}, el("span", { class: "warn" }, "Not measured: " + dk.error + ". "), how));
  const sub = el("span", {}, "Below " + gbBytes(dk.minFreeBytes) + " GB free the node cleans up, leftovers first and its Actions cache last, until " +
    gbBytes(dk.targetFreeBytes) + " GB are free. Running jobs, volumes and the classes' images stay. ", how);
  const used = dk.totalBytes > 0 ? Math.min(100, Math.round((dk.totalBytes - dk.freeBytes) / dk.totalBytes * 100)) : 0;
  const last = dk.lastCleanup;
  return card("Disk of " + h.name, sub,
    el("div", { class: "cachek" },
      el("div", {}, el("div", { class: "l" }, "Free"), el("div", { class: "v" + (diskLow(dk) ? " warn" : "") }, gbBytes(dk.freeBytes), el("small", {}, " / " + gbBytes(dk.totalBytes) + " GB")),
        el("div", { class: "bar-m", title: used + " % used" }, el("i", { style: "width:" + used + "%;background:var(" + (diskLow(dk) ? "--warn" : "--disk") + ")" })),
        el("div", { class: "s" }, used + " % used")),
      el("div", { title: "since the scheduler started" }, el("div", { class: "l" }, "Cleanups"), el("div", { class: "v" }, String(dk.cleanups)),
        el("div", { class: "s" }, dk.freedBytes ? gbBytes(dk.freedBytes) + " GB freed" : "none needed yet")),
      last ? el("div", {}, el("div", { class: "l" }, "Last cleanup"), el("div", { class: "v" + (last.reached ? "" : " warn") }, "+" + gbBytes(Math.max(0, last.freeAfter - last.freeBefore)), el("small", {}, " GB")),
        el("div", { class: "s" + (last.reached ? "" : " warn") }, fmtWD.format(new Date(last.start)) + " · " +
          (last.steps || []).map((x) => (stepNames[x.name] || x.name) + (x.removed ? " (" + x.removed + ")" : "")).join(", ") +
          (last.reached ? "" : " · not enough: something else fills the disk"))) : ""));
}
// What the viewer opened (nodes on the overview, longer lists), kept in this browser.
const expanded = new Set();
try { for (const k of JSON.parse(localStorage.getItem("overview.open") || "[]")) expanded.add(k); } catch (_) { /* no storage */ }
function keepExpanded() { try { localStorage.setItem("overview.open", JSON.stringify([...expanded])); } catch (_) { /* not kept */ } }
// A small budget bar with its numbers above: in use / reserved, of what the node offers.
function mini(label, use, res, bud, color, fmt) {
  const pct = (v) => bud > 0 ? Math.min(100, Math.round(v / bud * 100)) : 0;
  return el("div", { class: "mm", title: "in use / reserved by the runners, of what the node offers them" },
    el("span", {}, label + " ", use == null ? "" : [el("b", {}, fmt(use)), " / "], fmt(res) + " of " + fmt(bud)),
    el("div", { class: "bar-m" }, el("i", { class: "res", style: "width:" + pct(res) + "%;background:" + color }),
      use == null ? "" : el("i", { style: "width:" + pct(use) + "%;background:" + color })));
}
// The runners of one host, oldest first, with job, use and duration.
function runnerTable(list, now) {
  if (!list.length) return el("div", { class: "empty" }, "No runner right now.");
  list.sort((a, b) => new Date(a.r.started) - new Date(b.r.started));
  return el("div", { class: "scroll" }, el("table", { class: "tight" },
    el("thead", {}, el("tr", {}, el("th", {}, "Class"), el("th", {}, "Job"), el("th", { class: "hide-s" }, "Repository"), el("th", {}, "Use"), el("th", {}, "for"))),
    el("tbody", {}, list.map(({ cls, repo, r }) => el("tr", {},
      el("td", {}, clsTag(cls)),
      el("td", {}, r.busy && r.job ? runLink(r.job) : el("span", { class: "small" }, r.busy ? "job taken before the scheduler restarted" : "ready, waiting for its job")),
      el("td", { class: "hide-s" }, repoLink((r.job && r.job.repo) || repo)),
      el("td", {}, usageCell(r.usage)),
      el("td", { class: "num" }, dur(now - new Date(r.busySince || r.started).getTime())))))));
}
const rangeLabel = () => prefs.hours + " h";

// ---- Graphs of the load over time (GET /api/history) ----
// The samples of all hosts added up per step; a host without a sample in a step adds nothing.
function sumHistory(h) {
  const by = new Map();
  for (const [name, pts] of Object.entries(h.hosts || {})) if (inLens(name)) for (const p of pts) {
    const s = by.get(p.t) || { t: p.t, cpu: 0, cpuRes: 0, cpuBud: 0, mem: 0, memRes: 0, memBud: 0, run: 0, wait: 0 };
    for (const k in s) if (k !== "t") s[k] += p[k] || 0;
    by.set(p.t, s);
  }
  return [...by.values()].sort((a, b) => a.t - b.t);
}
function charts(key, pts, now, big, suffix) {
  if (!hist || !(pts && pts.length)) return "";
  const c = (title, unit, fmt, series) => chart({ key: key + "/" + title, title: title + (suffix || ""), unit, fmt, series, pts: pts || [], now, big });
  return el("div", { class: "charts" },
    c("CPU", "cores", one, [
      { k: "cpuRes", kind: "area", color: "var(--cpu)", label: "reserved" },
      { k: "cpu", kind: "line", color: "var(--cpu)", label: "in use" },
      { k: "cpuBud", kind: "dash", label: "offered" }]),
    c("RAM", "GB", gbs, [
      { k: "memRes", kind: "area", color: "var(--mem)", label: "reserved" },
      { k: "mem", kind: "line", color: "var(--mem)", label: "in use" },
      { k: "memBud", kind: "dash", label: "offered" }]),
    big ? c("Jobs", "jobs", one, [
      { k: "run", kind: "line", color: "var(--ok)", label: "running" },
      { k: "wait", kind: "line", color: "var(--warn)", label: "waiting" }]) : "");
}
const SVGNS = "http://www.w3.org/2000/svg";
function svg(tag, attrs) {
  const e = document.createElementNS(SVGNS, tag);
  // A style attribute would break the page's content policy; the style property does not.
  for (const [k, v] of Object.entries(attrs)) if (k === "style") e.style.cssText = v; else e.setAttribute(k, v);
  return e;
}
function niceMax(v) {
  if (!(v > 0)) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  for (const m of [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]) if (m * p >= v - 1e-9) return m * p;
  return 10 * p;
}
// The pointer position over a graph, kept across refreshes so the tooltip stays.
let hover = null;
// One graph: areas, lines and a dashed limit over the chosen range, without a second axis.
function chart(c) {
  const W = 1000, H = 100;
  const step = hist.step * 1000, to = c.now, from = to - hist.hours * 3600e3;
  const pts = c.pts.filter((p) => p.t * 1000 + step > from).map((p) => ({ ...p, x: p.t * 1000 + step / 2 }));
  let ymax = 0;
  for (const p of pts) for (const s of c.series) ymax = Math.max(ymax, p[s.k] || 0);
  // Some room above the highest value, so the dashed limit does not run along the top edge.
  ymax = niceMax(1.1 * (c.unit === "GB" ? ymax / 1024 : ymax)) * (c.unit === "GB" ? 1024 : 1);
  const X = (t) => (Math.min(to, Math.max(from, t)) - from) / (to - from) * W, Y = (v) => H - v / ymax * H;
  // A gap of more than two steps (the host was silent) breaks the lines.
  const segs = [];
  for (const p of pts) {
    const seg = segs[segs.length - 1];
    if (seg && p.x - seg[seg.length - 1].x <= 2.5 * step) seg.push(p); else segs.push([p]);
  }
  const g = svg("svg", { viewBox: "0 0 " + W + " " + H, preserveAspectRatio: "none", "aria-hidden": "true" });
  g.append(svg("line", { x1: 0, x2: W, y1: H / 2, y2: H / 2, stroke: "var(--line)", "vector-effect": "non-scaling-stroke" }));
  for (const s of c.series) for (const seg of segs) {
    // A lone sample is drawn across its step.
    const xy = seg.length === 1 ? [[X(seg[0].x - step / 2), Y(seg[0][s.k])], [X(seg[0].x + step / 2), Y(seg[0][s.k])]]
      : seg.map((p) => [X(p.x), Y(p[s.k])]);
    const d = xy.map(([x, y], i) => (i ? "L" : "M") + x.toFixed(1) + " " + y.toFixed(1)).join("");
    if (s.kind === "area") {
      g.append(svg("path", { d: d + "L" + xy[xy.length - 1][0].toFixed(1) + " " + H + "L" + xy[0][0].toFixed(1) + " " + H + "Z",
        fill: s.color, "fill-opacity": ".22", stroke: "none" }));
    } else {
      g.append(svg("path", { d, fill: "none", stroke: s.kind === "dash" ? "var(--muted)" : s.color, "stroke-width": s.kind === "dash" ? 1.5 : 2,
        "stroke-dasharray": s.kind === "dash" ? "10 8" : "", "stroke-linejoin": "round", "vector-effect": "non-scaling-stroke" }));
    }
  }
  const tip = el("div", { class: "tip", hidden: "" }), cross = el("div", { class: "cross", hidden: "" });
  const plot = el("div", { class: "plot" }, g, cross, tip,
    pts.length ? el("span", { class: "ymax" }, c.fmt(ymax) + " " + c.unit) : el("div", { class: "nodata" }, "no reports in this range"));
  const show = (frac) => {
    const t = from + frac * (to - from);
    let best = null;
    for (const p of pts) if (!best || Math.abs(p.x - t) < Math.abs(best.x - t)) best = p;
    if (!best || Math.abs(best.x - t) > step) { tip.hidden = cross.hidden = true; return; }
    const at = X(best.x) / W * 100;
    cross.hidden = tip.hidden = false;
    cross.style.left = at + "%";
    tip.style.left = at > 60 ? "" : "calc(" + at + "% + 8px)";
    tip.style.right = at > 60 ? "calc(" + (100 - at) + "% + 8px)" : "";
    tip.replaceChildren(el("div", { class: "small" }, fmtHM.format(new Date(best.t * 1000))),
      ...c.series.map((s) => el("div", {}, s.label + ": ", el("b", {}, c.fmt(best[s.k] || 0) + " " + c.unit))));
  };
  plot.addEventListener("pointermove", (e) => {
    const r = plot.getBoundingClientRect();
    hover = { key: c.key, frac: Math.min(1, Math.max(0, (e.clientX - r.left) / r.width)) };
    show(hover.frac);
  });
  plot.addEventListener("pointerleave", () => { hover = null; tip.hidden = cross.hidden = true; });
  if (hover && hover.key === c.key) show(hover.frac);
  const legend = el("span", { class: "legend" }, c.series.map((s) =>
    el("span", {}, el("i", { class: s.kind === "area" ? "" : s.kind, style: "background:" + (s.color || "") + (s.kind === "area" ? ";opacity:.35" : "") }), s.label)));
  return el("div", { class: "card chart" + (c.big ? " big" : "") },
    el("div", { class: "head" }, el("b", {}, c.title), legend),
    plot,
    el("div", { class: "xaxis" }, el("span", {}, fmtHM.format(new Date(from))), el("span", {}, fmtHM.format(new Date((from + to) / 2))), el("span", {}, "now")));
}
// ---- The coordinator's journal (GET /api/journal): what it did with every job, and why ----
let jrn = [], jrnEpoch = "", jrnSeq = 0;
async function loadJournal() {
  try {
    for (let round = 0; round < 2; round++) {
      const r = await fetch("api/journal?after=" + jrnSeq, { cache: "no-store" });
      if (!r.ok) return;
      const j = await r.json();
      if (j.epoch !== jrnEpoch) {
        // A new numbering (the overview restarted): read it all again.
        const fresh = jrnEpoch === "";
        jrn = []; jrnSeq = 0; jrnEpoch = j.epoch;
        if (!fresh || (j.entries || []).length === 0 || j.entries[0].seq !== 1) continue;
      }
      for (const e of j.entries || []) { e.t = new Date(e.time).getTime(); jrn.push(e); jrnSeq = Math.max(jrnSeq, e.seq); }
      if (jrn.length > 5000) jrn = jrn.slice(jrn.length - 5000);
      return;
    }
  } catch (_) { /* the journal waits for the next refresh */ }
}

// ---- Jobs: the journal and the nodes' own reports joined into one line per job ----
const bareRepo = (r) => String(r || "").replace(/^https:\/\/github\.com\//, "");
const jobKey = (repo, runId, name) => bareRepo(repo) + "#" + (runId || "") + "#" + (name || "");
const failedResult = (r) => /fail/i.test(r || "");
// jobsOf returns the jobs that waited, ran or ended since from, newest activity first within
// waiting, running and finished. Each: cls, repo, name, runId, node, queued, seen, start, end,
// result, state (waiting|running|done|failed), why (the coordinator's reason or the node's),
// count (for a node's own waiting jobs, which have no details).
function jobsOf(o, now, from) {
  const all = [], alias = new Map();
  const jobFor = (key, more) => {
    let j = alias.get(key);
    if (!j) { j = { waits: [], coord: false }; all.push(j); alias.set(key, j); }
    for (const k of more) if (k && !alias.has(k)) alias.set(k, j);
    return j;
  };
  for (const e of jrn) {
    if (!e.kind.startsWith("job-")) continue;
    const req = e.request ? "r:" + e.repo + "#" + e.request : "";
    const named = e.runId && e.job ? jobKey(e.repo, e.runId, e.job) : "";
    if (!req && !named) continue;
    const j = jobFor(req || named, [named]);
    j.coord = true;
    j.cls = j.cls || e.class; j.repo = j.repo || bareRepo(e.repo); j.name = j.name || e.job; j.runId = j.runId || e.runId;
    if (e.queuedAt && !j.queued) j.queued = new Date(e.queuedAt).getTime();
    switch (e.kind) {
      case "job-seen": j.seen = j.seen || e.t; break;
      case "job-waits": j.waits.push({ t: e.t, why: e.reason }); break;
      case "job-assigned": j.node = e.node; j.why = e.reason; j.at = e.t; break;
      case "job-moved": j.node = e.node; j.why = "moved from " + e.from + ": " + e.reason; j.at = e.t; break;
      case "job-returned": j.node = ""; j.waits.push({ t: e.t, why: e.from + " gave it back: " + e.reason }); break;
      case "job-started": j.start = j.start || e.t; j.node = e.node || j.node; break;
      case "job-ended": j.end = e.t; j.result = e.result || "ended"; j.node = e.node || j.node; break;
    }
  }
  for (const h of o.hosts) {
    const st = h.state;
    if (!st) continue;
    for (const e of st.events || []) {
      if (!e.job || !["job-start", "job-finish", "job-gone"].includes(e.kind)) continue;
      const j = jobFor(jobKey(e.job.repo, e.job.runId, e.job.name), []);
      const t = new Date(e.time).getTime();
      j.cls = j.cls || e.class; j.repo = j.repo || e.job.repo; j.name = j.name || e.job.name; j.runId = j.runId || e.job.runId;
      if (e.job.queuedAt && !j.queued) j.queued = new Date(e.job.queuedAt).getTime();
      j.node = j.node || h.name;
      if (e.kind === "job-start") j.start = j.start || t;
      else { j.end = j.end || t; j.result = j.result || (e.kind === "job-gone" ? "cancelled before it ran" : e.result || "done"); }
    }
    for (const c of st.classes || []) {
      for (const r of c.runnerList || []) {
        if (!r.busy || !r.job) continue;
        const j = jobFor(jobKey(r.job.repo, r.job.runId, r.job.name), []);
        j.cls = j.cls || c.name; j.repo = j.repo || r.job.repo; j.name = j.name || r.job.name; j.runId = j.runId || r.job.runId;
        j.node = h.name; j.start = j.start || new Date(r.busySince || r.started).getTime(); j.live = true;
      }
    }
  }
  const out = [];
  for (const j of all) {
    j.state = j.end ? (failedResult(j.result) ? "failed" : "done") : j.start ? "running" : "waiting";
    // A coordinated job that never started and was not heard of for long is gone from GitHub.
    const lastHeard = Math.max(j.seen || 0, j.at || 0, ...j.waits.map((w) => w.t));
    if (j.state === "waiting" && now - lastHeard > 48 * 3600e3) continue;
    if (j.state === "running" && !j.live && j.coord && now - j.start > 24 * 3600e3) continue;
    if ((j.end || now) < from) continue;
    if (j.state === "waiting") {
      const w = j.waits[j.waits.length - 1];
      const c = j.node && nodeClass(o, j.node, j.cls);
      j.why = j.node ? (c && reason(c) ? "waits on " + j.node + ": " + reason(c) : "handed to " + j.node + ": " + (j.why || "")) : (w ? w.why : "taken from GitHub");
    } else if (!j.coord) j.why = "taken by " + j.node + " itself (not coordinated)";
    out.push(j);
  }
  // The waiting jobs of classes a node takes from GitHub itself: the node knows only how many.
  for (const h of o.hosts) {
    if (!h.state || h.status !== "ok") continue;
    for (const c of h.state.classes || []) {
      if ((c.coordinated && jrn.length) || !(c.waiting > 0)) continue;
      out.push({ cls: c.name, repo: c.repo, name: "", node: h.name, count: c.waiting, state: "waiting", waits: [],
        queued: c.waitingSince ? new Date(c.waitingSince).getTime() : now, why: reason(c) || "starting now" });
    }
  }
  const rank = { waiting: 0, running: 1, failed: 2, done: 2 };
  return out.sort((a, b) => rank[a.state] - rank[b.state] ||
    (a.state === "waiting" ? (a.queued || a.seen || 0) - (b.queued || b.seen || 0)
      : a.state === "running" ? b.start - a.start : b.end - a.end));
}
function nodeClass(o, node, cls) {
  const h = o.hosts.find((x) => x.name === node);
  return h && h.state && (h.state.classes || []).find((c) => c.name === cls);
}
const jobBegin = (j) => j.queued || j.seen || j.start || j.end || 0;
// What a job's line says about where it is: its node and its time.
function jobWhere(j, now) {
  switch (j.state) {
    case "waiting": return (j.node ? "on " + j.node + " · " : "") + "waiting " + dur(now - jobBegin(j));
    case "running": return j.node + " · running " + dur(now - j.start);
    case "failed": return (j.node || "–") + " · failed" + (j.start ? " after " + dur(j.end - j.start) : "");
    default: return (j.node || "–") + " · " + (j.start ? "done in " + dur(j.end - j.start) : j.result);
  }
}
const stateLabel = (j) => ({ waiting: "waiting", running: "running", failed: "failed", done: j.start ? "done" : "gone" })[j.state];
const jobTitle = (j) => [el("b", {}, j.cls), " ", j.count ? (j.count > 1 ? "×" + j.count : "1 job") : j.runId && j.repo ? el("a", { href: "https://github.com/" + j.repo + "/actions/runs/" + j.runId, target: "_blank", rel: "noopener" }, j.name || "job") : (j.name || "job")];

// jobLanes draws every job as a line over [from, now]: in GitHub's queue, waiting for room,
// running, failed; beside it where it went and why. Long groups show their first lines only.
function jobLanes(jobs, from, now, key) {
  const span = Math.max(1, now - from);
  const x = (t) => Math.min(100, Math.max(0, (t - from) / span * 100));
  const seg = (a, b, cls, title) => b > from && a < now ? el("i", { class: cls, title, style: "left:" + x(a) + "%;width:" + Math.max(0.6, x(b) - x(a)) + "%" }) : "";
  const groups = [["waiting", "Waiting"], ["running", "Running"], ["ended", "Finished"]];
  const rows = [];
  for (const [g, label] of groups) {
    const list = jobs.filter((j) => (g === "ended" ? j.state === "done" || j.state === "failed" : j.state === g));
    if (!list.length) continue;
    const k = key + ":" + g, open = expanded.has(k), shown = open ? list : list.slice(0, 12);
    rows.push(el("div", { class: "lgrp" }, label + " · " + list.length));
    for (const j of shown) {
      const q = j.queued || j.seen || j.start || now, w = j.seen || q, s = j.start || (j.state === "waiting" ? now : j.end || now);
      const lane = el("div", { class: "lane" },
        seg(q, Math.max(q, Math.min(w, s)), "ph-q", "in GitHub's queue"),
        seg(w, s, "ph-w", "waiting for room"),
        j.start ? seg(j.start, j.end || now, "ph-r", "running") : "",
        j.state === "failed" ? seg(j.end - span / 200, j.end, "ph-f", "failed") : "");
      rows.push(el("div", { class: "c nm" }, el("div", {}, ...jobTitle(j)), el("div", { class: "sm" }, j.repo || "")),
        el("div", { class: "c" }, lane),
        el("div", { class: "c why" }, el("div", { class: j.state === "failed" ? "bad" : j.state === "waiting" ? "warn" : "" }, jobWhere(j, now)), el("div", { class: "sm" }, j.why || "")));
    }
    if (list.length > 12) {
      const b = el("button", { type: "button", class: "lnk more2 lgrp" }, open ? "show the first 12" : "show all " + list.length);
      b.onclick = () => { if (open) expanded.delete(k); else expanded.add(k); keepExpanded(); render(last); };
      rows.push(b);
    }
  }
  if (!rows.length) return el("div", { class: "empty" }, "No job in the last " + rangeLabel() + ".");
  const ax = [0, 1, 2].map((i) => el("span", {}, fmtHM.format(new Date(from + i * span / 3))));
  return el("div", {},
    el("div", { class: "jlegend" }, el("span", {}, el("i", { class: "sw ph-q" }), "in GitHub's queue"), el("span", {}, el("i", { class: "sw ph-w" }), "waiting for room"),
      el("span", {}, el("i", { class: "sw ph-r" }), "running"), el("span", {}, el("i", { class: "sw ph-f" }), "failed")),
    el("div", { class: "jt" }, el("div", { class: "h" }, "Job"), el("div", { class: "h ax" }, ...ax, el("span", {}, "now")), el("div", { class: "h" }, "Where and why"), ...rows));
}
// jobList is the dashboard's list of jobs: waiting and running first, then those that ended.
function jobList(jobs, now, key) {
  if (!jobs.length) return el("div", { class: "empty" }, "No job in the last " + rangeLabel() + ".");
  const open = expanded.has(key), shown = open ? jobs : jobs.slice(0, 15);
  const more = jobs.length > 15 ? el("button", { type: "button", class: "lnk more2" }, open ? "show the first 15" : "show all " + jobs.length) : "";
  if (more) more.onclick = () => { if (open) expanded.delete(key); else expanded.add(key); keepExpanded(); render(last); };
  return el("div", {}, el("table", { class: "jl" },
    el("thead", {}, el("tr", {}, el("th", {}, "State"), el("th", {}, "Job"), el("th", {}, "Node"), el("th", { class: "num" }, "Time"), el("th", {}, "Why"))),
    el("tbody", {}, shown.map((j) => el("tr", {},
      el("td", { class: "st-" + j.state }, stateLabel(j)),
      el("td", { class: "jc" }, el("div", {}, ...jobTitle(j)), el("div", { class: "sm" }, j.repo || "")),
      el("td", {}, j.node ? el("a", { href: hostHref(j.node) }, j.node) : "–"),
      el("td", { class: "num" }, dur((j.state === "waiting" ? now : j.state === "running" ? now : j.end) - (j.state === "waiting" ? jobBegin(j) : j.start || j.end))),
      el("td", { class: "sm2" }, shortWhy(j)))))), more);
}
// shortWhy leaves out of the reason the node the list already names in its own column.
function shortWhy(j) {
  const w = j.why || "";
  if (!j.node) return w;
  if (w === "taken by " + j.node + " itself (not coordinated)") return "not coordinated";
  for (const p of ["waits on " + j.node + ": ", "handed to " + j.node + ": ", j.node + " "]) if (w.startsWith(p)) return w.slice(p.length);
  return w;
}

// ---- Building blocks ----
// moreButton opens a list longer than first, or closes it again; the choice stays in this browser.
function moreButton(n, key, first) {
  if (n <= first) return "";
  const open = expanded.has(key);
  const b = el("button", { type: "button", class: "lnk more2" }, open ? "show the first " + first : "show all " + n);
  b.onclick = () => { if (open) expanded.delete(key); else expanded.add(key); keepExpanded(); render(last); };
  return b;
}
// A row of key numbers, each with its name above and a line of detail below.
function kpis(items) {
  return el("section", { class: "card kpis" }, ...items.map(({ l, v, cls, s, title }) => el("div", { class: "kpi", title: title || "" },
    el("div", { class: "l" }, l), el("div", { class: "v" + (cls ? " " + cls : "") }, v), el("div", { class: "s" }, ...[s || ""].flat()))));
}
function card(title, sub, ...body) {
  return el("section", { class: "card pad" }, el("h2", { class: "ct2" }, title), sub ? el("p", { class: "csub" }, sub) : "", ...body);
}
const median = (v) => { if (!v.length) return 0; const s = [...v].sort((a, b) => a - b); return s[Math.floor(s.length / 2)]; };
// jobNumbers counts the jobs of the given nodes: running and waiting now, finished, failed and
// the wait before the start over the range.
function jobNumbers(o, jobs, names, now) {
  let running = 0, waiting = 0, oldest = 0;
  for (const h of o.hosts) {
    if (!h.state || !names.has(h.name)) continue;
    for (const c of h.state.classes || []) {
      running += c.busy || 0;
      if (!c.coordinated || !jrn.length) {
        waiting += c.waiting || 0;
        if (c.waiting > 0 && c.waitingSince) oldest = Math.max(oldest, now - new Date(c.waitingSince).getTime());
      }
    }
  }
  for (const j of jobs) if (j.state === "waiting" && !j.count && (!j.node || names.has(j.node))) { waiting++; oldest = Math.max(oldest, now - jobBegin(j)); }
  const ended = jobs.filter((j) => (j.state === "done" || j.state === "failed") && j.start);
  const waits = jobs.filter((j) => j.start && j.queued && j.start >= now - prefs.hours * 3600e3).map((j) => Math.max(0, j.start - j.queued));
  return { running, waiting, oldest, finished: ended.length, failed: ended.filter((j) => j.state === "failed").length, waitMed: median(waits), waitMax: Math.max(0, ...waits), waits: waits.length };
}
const loadKpi = (label, use, res, bud, fmt, unit) => ({ l: label + " in use", v: fmt(use == null ? res : use),
  s: (use == null ? "reserved · " : "") + "of " + fmt(bud) + unit + " offered · " + fmt(res) + " reserved", title: "in use by the runners / reserved for them / what the nodes offer to jobs" });

// ---- Dashboard: all nodes, at a glance ----
function dashboardView(o, now, jobs, events) {
  const active = o.hosts.filter((h) => h.status === "ok" && h.state);
  const n = jobNumbers(o, jobs, new Set(o.hosts.map((h) => h.name)), now);
  const off = o.hosts.filter((h) => !(h.status === "ok" && h.state));
  const box = $("v-dashboard");
  box.replaceChildren(
    kpis([
      { l: "Running", v: n.running, s: "on " + new Set(jobs.filter((j) => j.state === "running").map((j) => j.node)).size + " of " + active.length + " nodes" },
      { l: "Waiting", v: n.waiting, cls: n.waiting ? "warn" : "", s: n.waiting ? "longest " + dur(n.oldest) : "nothing waits" },
      { l: "Finished · " + rangeLabel(), v: n.finished, s: n.failed ? el("span", { class: "bad" }, n.failed + " failed") : "none failed" },
      { l: "Wait before start · " + rangeLabel(), v: n.waits ? dur(n.waitMed) : "–", s: n.waits ? "median · longest " + dur(n.waitMax) : "no job started" },
      { l: "Nodes", v: el("span", {}, String(active.length), el("small", {}, " / " + o.hosts.length)), cls: off.some((h) => h.status === "lost") ? "bad" : "",
        s: off.length ? off.map((h) => h.name + " " + hostLook(h, now)[1]).join(" · ") : "all reporting" }]),
    el("div", { class: "dg" },
      card("Load per node", "Strong: in use. Light: reserved for running jobs. The whole bar: what the node offers to jobs.",
        el("div", { class: "ncards" }, ...o.hosts.map((h) => nodeCard(h, o, now)))),
      el("div", {},
        card("Needs attention", "Only what someone should look at.", ...attention(o, now, jobs, events)),
        installCard(o))),
    card("All jobs · now and last " + rangeLabel(), "Waiting and running first. Why: what the coordinator decided, or why the node holds the job back. The whole path of every job is in the job flow.",
      jobList(jobs, now, "dash:jobs")));
}
function nodeCard(h, o, now) {
  const st = h.state, on = h.status === "ok" && st;
  const look = hostLook(h, now);
  const body = [el("div", { class: "t" }, dot(look[0]), el("span", { class: "nn" }, h.name),
    st && st.capacity ? el("small", {}, (st.capacity.cpus || 0) + " cores · " + gb(st.capacity.memoryMB || 0)) : "")];
  if (on) {
    const t = sumLoad([h]);
    body.push(el("div", { class: "jobs" }, el("b", {}, t.running), " running · ", el("b", { class: t.waiting ? "warn" : "" }, t.waiting), " waiting"),
      mini("CPU", t.cpuUse, t.used.cpu, t.budget.cpu, "var(--cpu)", one), mini("RAM", t.memUse, t.used.memoryMB, t.budget.memoryMB, "var(--mem)", gbs));
    const ac = st.actionsCache;
    if (ac && !ac.error) body.push(cacheBar(ac));
    const ph = hostPhase(h, now), offl = offlineClasses(h, now);
    if (offl.length) body.push(el("div", { class: "sm bad" }, classList(offl.flatMap((g) => g.names)) + ": no connection to GitHub"));
    else if (diskLow(st.disk)) body.push(el("div", { class: "sm warn" }, "Disk low: " + gbBytes(st.disk.freeBytes) + " GB free"));
    else if (ac && ac.error) body.push(el("div", { class: "sm warn" }, "Actions cache off: jobs use GitHub's"));
    else if (ph) body.push(el("div", { class: "sm phase" }, ph));
    else if (behind(st, o)) body.push(el("div", { class: "sm warn" }, "runs " + st.version + " · needs an update"));
  } else body.push(el("div", { class: "jobs" }, look[1]));
  return el("a", { class: "ncard" + (on ? "" : " dim"), href: hostHref(h.name) }, ...body);
}
// attention lists what needs a look, newest first: nodes that went silent, classes without
// GitHub, jobs that wait long, failed jobs, the coordinator out of reach.
function attention(o, now, jobs, events) {
  const items = [];
  const add = (t, kind, cls, ...text) => items.push({ t, node: el("div", { class: "alert2" }, el("time", {}, t ? fmtHM.format(new Date(t)) : ""), el("div", {}, el("span", { class: "k " + cls }, kind), " · ", ...text)) });
  const co = (o.services || {}).coordinator;
  if (co && co.reachable === false) add(now, "Coordinator", "bad", "the overview does not reach it: coordinated nodes get no new jobs");
  for (const h of o.hosts) {
    if (h.status === "lost") add(new Date(h.lastSeen).getTime(), "Silent", "bad", el("a", { href: hostHref(h.name) }, h.name), " · " + hostLook(h, now)[1]);
    const ac = h.status === "ok" && h.state && h.state.actionsCache;
    const dk = h.status === "ok" && h.state && h.state.disk;
    if (diskLow(dk)) add(now, "Disk low", "warn", el("a", { href: hostHref(h.name) }, h.name), " · " + gbBytes(dk.freeBytes) + " GB free" +
      (dk.lastCleanup && !dk.lastCleanup.reached ? " · the cleanup could not free enough" : " · cleaning up"));
    if (ac && ac.error) add(now, "Cache off", "warn", el("a", { href: hostHref(h.name) }, h.name), " · " + ac.error + " · jobs use GitHub's cache");
    const ic = h.status === "ok" && h.state && h.state.imageCache;
    if (ic && ic.error) add(now, "Image cache off", "warn", el("a", { href: hostHref(h.name) }, h.name), " · " + ic.error + " · jobs pull from Docker Hub");
    if (h.status === "ok") for (const g of offlineClasses(h, now)) add(now - g.ms, "No GitHub", "bad", el("a", { href: hostHref(h.name) }, h.name), " · " + classList(g.names) + (g.reason ? " · " + g.reason : ""));
  }
  for (const j of jobs) if (j.state === "waiting" && now - jobBegin(j) > 5 * 60e3)
    add(jobBegin(j), "Waiting " + dur(now - jobBegin(j)), "warn", j.cls + (j.count > 1 ? " ×" + j.count : j.name ? " · " + j.name : ""), " · ", j.why || "");
  for (const e of jrn) if (now - e.t < prefs.hours * 3600e3 && (e.kind === "class-refused" || e.kind === "node-silent"))
    add(e.t, e.kind === "class-refused" ? "Refused" : "Silent", "warn", (e.node || "") + (e.class ? " · " + e.class : "") + (e.reason ? " · " + e.reason : ""));
  for (const { host, e } of events) if (e.kind === "job-finish" && jobResult(e) === "Failed" && now - new Date(e.time).getTime() < prefs.hours * 3600e3)
    add(new Date(e.time).getTime(), "Failed", "bad", e.class + " · ", runLink(e.job), " on " + host);
  for (const { host, e } of events) if (e.kind === "backoff" && now - new Date(e.time).getTime() < prefs.hours * 3600e3)
    add(new Date(e.time).getTime(), "Backoff", "warn", host + " · " + e.class + " · " + eventText(e));
  items.sort((a, b) => b.t - a.t);
  if (!items.length) return [el("div", { class: "quiet" }, "All good.")];
  return items.slice(0, 6).map((x) => x.node).concat(items.length > 6 ? [el("div", { class: "sm" }, items.length - 6 + " more in the job flow and on the nodes' pages")] : []);
}
// installCard says in three lines whether every part runs the newest build; the buttons are
// on Settings › Installation.
function installCard(o) {
  const sv = o.services || {}, up = sv.updater, co = sv.coordinator;
  const reporting = o.hosts.filter((h) => h.state && (h.status === "ok" || h.status === "lost"));
  const stale = reporting.filter((h) => behind(h.state, o));
  const line = (ok, name, ver, more) => el("span", { class: "il" }, dot(ok ? "var(--ok)" : "var(--warn)"), name, ver ? el("span", { class: "ver" }, ver) : "", more || "");
  const avail = up && up.available && up.newer;
  return card("Installation", "Versions and updates.",
    el("div", { class: "inst" }, line(!avail, "Overview", o.version),
      co ? line(co.reachable && !co.differs, "Coordinator", co.version, co.reachable ? "" : el("span", { class: "bad" }, " not reachable")) : "",
      line(!stale.length, "Nodes", (reporting.length - stale.length) + " of " + reporting.length + " current")),
    el("div", { class: "inst" },
      avail ? el("span", { class: "warn" }, up.available.version + " available") : stale.length ? el("span", { class: "warn" }, stale.map((h) => h.name).join(", ") + " behind") : okLine("all up to date"),
      up && up.auto ? el("span", { class: "pill warn", title: "the overview, the coordinator" + (up.nodes ? " and the nodes" : "") + " update themselves" }, "Auto-update on (" + (up.follow || "releases") + ")") : "",
      el("a", { href: "#settings" }, "Settings ›")));
}

// ---- Job flow: what is handed out, why, and what it does to the nodes chosen ----
function lensBar(o) {
  const names = o.hosts.map((h) => h.name);
  const chip = (label, on, onclick, title) => { const b = el("button", { type: "button", class: "pick" + (on ? " on" : ""), "aria-pressed": String(on), title }, ...label); b.onclick = onclick; return b; };
  return [chip(["All nodes"], !lens.size, () => setLens([], names), "count every node"),
    ...names.map((n) => chip([n], lens.has(n), () => setLens(lens.has(n) ? [...lens].filter((x) => x !== n) : [...lens, n], names),
      lens.has(n) ? "leave " + n + " out" : "add " + n))];
}
function flowView(o, now, jobs, events) {
  const names = new Set(o.hosts.filter((h) => inLens(h.name)).map((h) => h.name));
  const where = lens.size ? [...lens].join(" + ") : "all nodes";
  const mine = jobs.filter((j) => j.node ? names.has(j.node) : true);
  const hosts = o.hosts.filter((h) => names.has(h.name) && h.status === "ok" && h.state);
  const t = hosts.length ? sumLoad(hosts) : null;
  const n = jobNumbers(o, mine, names, now);
  // With one node chosen, the flow also shows what belongs to that node alone.
  const h = lens.size === 1 ? o.hosts.find((x) => lens.has(x.name)) : null;
  const other = jrn.filter((e) => !e.kind.startsWith("job-") && e.t >= now - prefs.hours * 3600e3 && (!e.node || names.has(e.node))).reverse();
  const several = !h;
  $("v-flow").replaceChildren(
    el("div", { class: "lensbar" }, ...lensBar(o)),
    ...(h ? nodeHead(h, o, now) : []),
    kpis([
      { l: "Running", v: n.running, s: several ? hosts.filter((x) => sumLoad([x]).running).map((x) => x.name + " " + sumLoad([x]).running).join(" · ") || "none" : t ? "of " + t.runners + " runners" : "" },
      { l: "Waiting", v: n.waiting, cls: n.waiting ? "warn" : "", s: n.waiting ? "longest " + dur(n.oldest) : "nothing waits" },
      t ? loadKpi("CPU", t.cpuUse, t.used.cpu, t.budget.cpu, one, " cores") : { l: "CPU in use", v: "–" },
      t ? loadKpi("RAM", t.memUse, t.used.memoryMB, t.budget.memoryMB, gbs, " GB") : { l: "RAM in use", v: "–" },
      { l: "Finished · " + rangeLabel(), v: n.finished, s: n.failed ? el("span", { class: "bad" }, n.failed + " failed") : "none failed" }]),
    card("Load of " + where + " · last " + rangeLabel(), several ? "Added up over the chosen nodes." :
      "What the node offers to jobs, what its runners reserve and what they use." + (t && (t.ext.cpu || t.ext.memoryMB) ? " Other containers take " + t.ext.cpu + (t.ext.cpu === 1 ? " core / " : " cores / ") + gb(t.ext.memoryMB) + "." : ""),
      charts("flow", hist && (h ? hist.hosts[h.name] : sumHistory(hist)), now, false, "") || el("div", { class: "empty" }, "No history yet: it builds up from the reports.")),
    h && h.state ? card("Classes on " + h.name, "What it runs, how much of it, and what holds jobs back.", classTable(h.state.classes || [])) : "",
    h ? cacheCard(h) : "",
    h ? imageCard(h) : "",
    hosts.length ? jobStatsCard(hosts, several) : "",
    h ? diskCard(h) : "",
    card("Every job: from GitHub to a node", "One line per job over the last " + rangeLabel() + ": how long it sat in GitHub's queue, waited for room and ran, and on the right where it went and why.",
      jobLanes(mine, now - prefs.hours * 3600e3, now, "flow")),
    ...(h ? nodeLogs(h, now, events, t) : [other.length ? card("Classes and nodes at the coordinator", "Sessions with GitHub, refused classes, silent nodes.", journalTable(other.slice(0, 30))) : ""]));
}
// nodeHead: the state, version and update of the one node the flow shows.
function nodeHead(h, o, now) {
  const st = h.state, look = hostLook(h, now);
  return [el("div", { class: "mh" }, el("p", {}, dot(look[0]), el("b", {}, h.name), " · ", el("span", {}, look[1]), st ? [" · ", ...hostMeta(h, o)] : "",
    st && st.capacity && (st.capacity.gpus || []).length ? " · GPU " + st.capacity.gpus.join(", ") : "",
    st && st.until ? (st.accepting ? " · takes jobs until " : " · no new jobs until ") + fmtDay(st.until) : "",
    cfgOn ? [" · ", el("a", { href: "#settings/nodes/" + encodeURIComponent(h.name) }, "settings ›")] : ""), updateLine(h, o)),
  ...(h.status === "ok" ? offlineLines([h], now) : []),
  ...(st && hostPhase(h, now) && !(st.update && st.update.state === "running") ? [el("div", { class: "small phase", style: "margin-bottom:14px" }, hostPhase(h, now))] : [])];
}
// nodeLogs: the runners of the one node, what its scheduler decided and what the coordinator did with it.
function nodeLogs(h, now, events, t) {
  const name = h.name;
  const mineJ = jrn.filter((e) => e.node === name || e.from === name).slice(-500).reverse();
  return [t ? card("Runners now", "", runnerTable(t.list, now)) : "",
    card("Decisions of " + name, "What the node decided for its classes: runners started, jobs held back and why, failed starts, overrides.",
      el("div", { class: "scroll" }, eventTable(events.filter((x) => x.host === name), false, "log:" + name))),
    card("The coordinator about " + name, "Jobs it handed to the node or moved away, classes it refused, times the node went silent.",
      mineJ.length ? el("div", { class: "scroll" }, journalTable(expanded.has("jr:" + name) ? mineJ : mineJ.slice(0, 15)), moreButton(mineJ.length, "jr:" + name, 15))
        : el("div", { class: "empty" }, "Nothing yet: the node takes its jobs from GitHub itself, or the coordinator did nothing with it."))];
}
const journalWhat = (e) => ({ "class-online": "connected to GitHub", "class-offline": "no session with GitHub", "class-refused": "refused", "node-silent": "node silent",
  "jobs-unknown": e.count + " job(s) without details", "job-assigned": "handed to " + e.node, "job-moved": "moved " + e.from + " → " + e.node, "job-waits": "waits",
  "job-returned": "given back by " + e.from, "job-seen": "taken from GitHub", "job-started": "started on " + e.node, "job-ended": "ended (" + (e.result || "") + ") on " + e.node })[e.kind] || e.kind;
function journalTable(list) {
  return el("table", { class: "evt" }, el("thead", {}, el("tr", {}, el("th", {}, "Time"), el("th", {}, "Class"), el("th", {}, "What"), el("th", {}, "Why"))),
    el("tbody", {}, list.map((e) => el("tr", {}, el("td", { class: "num" }, fmtTime.format(new Date(e.t))), el("td", {}, e.class || "–"),
      el("td", {}, journalWhat(e) + (e.job ? " · " + e.job : "")), el("td", { class: "sm2" }, e.reason || "")))));
}

// ---- Settings: the installation with its updates, the shared classes, overrides, a new node ----
function settingsView(o, now, tab, host) {
  if (tab === "install") $("s-install").replaceChildren(...installTable(o, now));
  if (tab === "nodes") $("s-nodepick").replaceChildren(...o.hosts.map((h) => el("a", { class: "pick", href: "#settings/nodes/" + encodeURIComponent(h.name), "aria-pressed": String(h.name === host) }, h.name)));
}
// updateAll: the overview and the coordinator first; the nodes follow once the overview runs
// the new build, because a node fetches the overview's version.
let updateAllTarget = "";
try { updateAllTarget = localStorage.getItem("overview.updateAll") || ""; } catch (_) { /* no storage */ }
function keepUpdateAll(v) { updateAllTarget = v; try { if (v) localStorage.setItem("overview.updateAll", v); else localStorage.removeItem("overview.updateAll"); } catch (_) { /* not kept */ } }
const post = (url) => fetch(url, { method: "POST", headers: { "X-Requested-By": "overview" } }).then(async (r) => { if (!r.ok) throw new Error((await r.text()).trim() || "HTTP " + r.status); });
const staleNodes = (o) => o.hosts.filter((h) => h.status === "ok" && h.state && behind(h.state, o) && h.state.update && h.state.update.state !== "running" && !h.updateRequested);
async function updateNodes(o) {
  const fails = [];
  for (const h of staleNodes(o)) await post("api/hosts/" + encodeURIComponent(h.name) + "/update").catch(() => fails.push(h.name));
  return fails;
}
// followUpdateAll sends the nodes their update once the overview runs the build "Update all" asked for.
function followUpdateAll(o) {
  if (!updateAllTarget || !o.updates) return;
  const up = (o.services || {}).updater;
  if (up && up.update && up.update.state === "failed") { keepUpdateAll(""); return; }
  if (o.version !== updateAllTarget) return;
  keepUpdateAll("");
  updateNodes(o).then(() => refresh());
}
function installTable(o, now) {
  const sv = o.services || {}, up = sv.updater, co = sv.coordinator;
  const avail = up && up.available && up.newer;
  const nodes = staleNodes(o);
  const rows = [];
  // The overview, the coordinator and the MCP server update together: one image, one rollback.
  let state = up ? (up.status === "lost" ? el("span", { class: "bad" }, "updater silent") : okLine("running")) : okLine("running");
  let action = "";
  if (up && up.update && up.update.state === "running") action = el("span", { class: "phase" }, "updating to " + up.update.target + " …");
  else if (avail && up.updateRequested) action = el("span", { class: "sm" }, "update to " + up.available.version + " requested");
  else if (avail && o.servicesUpdates) action = postButton("Update to " + up.available.version, "api/services/update", "update the overview, the coordinator and the MCP server to " + up.available.version + "; they go back together if one does not start");
  else if (avail) action = el("span", { class: "warn" }, up.available.version + " available");
  else if (up) action = okLine("up to date");
  else action = el("span", { class: "sm" }, "no updater beside the overview: update it with your deployment");
  if (up && up.update && up.update.state === "failed") action = [action, " ", el("span", { class: "bad", title: up.update.message || "" }, "last update failed")];
  rows.push(el("tr", {}, el("td", {}, el("b", {}, "Overview"), el("div", { class: "sm" }, "page, API" + (co ? ", coordinator" : "") + " and MCP server, updated together")),
    el("td", { class: "num" }, o.version || "?"), el("td", {}, state),
    el("td", {}, up ? (up.auto ? el("span", { class: "pill warn", title: "updates without anyone pressing a button" }, "automatic · " + (up.follow || "releases")) : "by hand") : "–"),
    el("td", {}, ...[action].flat())));
  if (co || o.config) {
    const reporting = o.hosts.filter((h) => h.state && (h.status === "ok" || h.status === "lost"));
    const coordinated = reporting.filter((h) => (h.state.classes || []).some((c) => c.coordinated));
    rows.push(el("tr", {}, el("td", {}, el("b", {}, "Coordinator"), el("div", { class: "sm" }, "hands out the jobs of " + coordinated.length + " of " + reporting.length + " nodes")),
      el("td", { class: "num" }, co && co.version || "?"),
      el("td", {}, !co ? "–" : co.reachable ? okLine("reachable") : el("span", { class: "bad" }, "not reachable")),
      el("td", {}, "with the overview"),
      el("td", {}, co && co.differs ? el("span", { class: "warn" }, "differs from the overview") : "")));
  }
  for (const h of o.hosts) {
    const st = h.state, look = hostLook(h, now);
    rows.push(el("tr", {}, el("td", {}, el("a", { href: hostHref(h.name) }, el("b", {}, h.name))),
      el("td", { class: "num" }, st && st.version || "–"),
      el("td", {}, el("span", { style: "color:" + look[0] }, look[1])),
      el("td", {}, st && st.update ? (st.update.auto ? "automatic" : "by hand") : "–"),
      el("td", {}, st ? updateLine(h, o) || (behind(st, o) ? el("span", { class: "warn" }, "needs " + o.version) : okLine("up to date")) : "")));
  }
  const all = el("button", { type: "button", class: "prim" }, "Update all");
  const msg = el("span", { class: "sm", role: "status" });
  all.disabled = !(avail && o.servicesUpdates && !up.updateRequested) && !(o.updates && nodes.length);
  all.title = "first the overview and the coordinator, then every node that runs an older scheduler; running jobs keep running";
  all.onclick = async () => {
    all.disabled = true;
    try {
      if (avail && o.servicesUpdates) {
        await post("api/services/update");
        keepUpdateAll(up.available.version);
        msg.textContent = "The overview updates to " + up.available.version + "; the nodes follow once it runs.";
      } else {
        const fails = await updateNodes(o);
        msg.textContent = fails.length ? "failed for " + fails.join(", ") : "The nodes update; running jobs keep running.";
      }
      refresh();
    } catch (err) { all.disabled = false; msg.className = "sm bad"; msg.textContent = "failed: " + err.message; }
  };
  if (updateAllTarget) msg.textContent = "The nodes follow once the overview runs " + updateAllTarget + ".";
  return [card("Installation", "Every part with its version and how it updates. A node fetches the overview's version, so the overview goes first.",
    el("div", { class: "scroll" }, el("table", {}, el("thead", {}, el("tr", {}, el("th", {}, "Part"), el("th", {}, "Version"), el("th", {}, "State"), el("th", {}, "Updates"), el("th", {}, ""))),
      el("tbody", {}, ...rows))),
    el("div", { class: "frow nob" }, all, msg),
    up && up.auto ? el("p", { class: "sm warn" }, "Automatic updates are on (view.json selfUpdate.auto). An error that does not stop a service from starting is not rolled back; whoever can push to " +
      (up.follow === "main" ? "the main branch" : "the releases") + " brings code with root rights to every node; the moment is not yours to choose (running jobs stay).") : "")];
}

// ---- Views and routes ----
const views = ["dashboard", "flow", "settings"];
const settingsTabs = [["", "Installation"], ["nodes", "Nodes"], ["classes", "Shared classes"], ["overrides", "Overrides"], ["add", "Add a node"]];
// Routes: #dashboard, #flow[/<node>], #settings[/nodes[/<node>]|/classes|/overrides|/add]. #flow/<node>
// chooses that node alone and becomes #flow; the old #machine/<node> links lead there too.
// The views that once were their own lead to where they went.
function route() {
  const [v, arg, tab] = (location.hash.slice(1) || "dashboard").split("/");
  if (v === "overrides") return { view: "settings", host: "", tab: "overrides" };
  if (v === "add") return { view: "settings", host: "", tab: "add" };
  if (v === "coordinator") return { view: "settings", host: "", tab: "" };
  if (v === "machine" && tab === "settings") return { view: "settings", host: decodeURIComponent(arg || ""), tab: "nodes" };
  if (v === "machine" || v === "flow") return { view: "flow", host: decodeURIComponent(arg || ""), tab: "" };
  if (v === "settings") return { view: "settings", host: arg === "nodes" ? decodeURIComponent(tab || "") : "", tab: ["nodes", "classes", "overrides", "add"].includes(arg) ? arg : "" };
  return { view: views.includes(v) ? v : "dashboard", host: "", tab: "" };
}
const titles = { dashboard: "Dashboard", flow: "Job flow", settings: "Settings" };
function showView() {
  const r = route();
  // A node's link: choose that node alone, then show the plain job flow.
  if (r.view === "flow" && r.host) {
    const all = last ? last.hosts.map((h) => h.name) : [r.host];
    if (all.includes(r.host)) { lens.clear(); lens.add(r.host); try { localStorage.setItem("overview.lens", JSON.stringify([...lens])); } catch (_) { /* not kept */ } }
    history.replaceState(null, "", "#flow");
    r.host = "";
  }
  if (r.view === "settings" && r.tab === "nodes" && !r.host && last && last.hosts.length) r.host = last.hosts[0].name;
  $("v-dashboard").hidden = r.view !== "dashboard";
  $("v-flow").hidden = r.view !== "flow";
  $("v-settings").hidden = r.view !== "settings";
  for (const [t, id] of [["", "s-install"], ["nodes", "s-nodes"], ["classes", "s-classes"], ["overrides", "v-overrides"], ["add", "s-add"]]) $(id).hidden = !(r.view === "settings" && r.tab === t);
  // The tabs of the settings, in the bar.
  const tabs = r.view === "settings" ? settingsTabs.filter(([t]) => cfgOn || (t !== "classes" && t !== "add" && t !== "nodes")) : [];
  $("vtabs").hidden = !tabs.length;
  $("vtabs").replaceChildren(...tabs.map(([t, label]) => el("a", { href: "#settings" + (t ? "/" + t : ""), "aria-pressed": String(t === r.tab) }, label)));
  $("title").textContent = titles[r.view];
  markNav(r);
  // The time range changes the dashboard and the job flow.
  $("range").hidden = !(r.view === "dashboard" || r.view === "flow");
  const cur = document.querySelector(".tabs a[aria-current]"), tabsEl = cur && cur.closest(".tabs");
  if (tabsEl && tabsEl.scrollWidth > tabsEl.clientWidth) tabsEl.scrollLeft = cur.offsetLeft - tabsEl.offsetLeft - 24;
  cfgOpen();
  return r;
}
window.addEventListener("hashchange", () => { showView(); if (last) render(last); window.scrollTo(0, 0); });
const okLine = (t) => el("span", { class: "ok" }, "✓ " + t);
function postButton(label, url, title) {
  const b = el("button", { type: "button", class: "ub", title }, label);
  b.onclick = async () => {
    b.disabled = true;
    try { await post(url); refresh(); } catch (err) { b.disabled = false; b.title = "failed: " + err.message; b.textContent = "Failed, retry"; }
  };
  return b;
}
// markNav marks the current place in the side bar: a node while the flow shows it alone.
function markNav(r) {
  const one = r.view === "flow" && lens.size === 1 ? [...lens][0] : "";
  for (const a of document.querySelectorAll(".side a.nav")) {
    const cur = a.dataset.host ? a.dataset.host === one : a.dataset.view === r.view && !one;
    if (cur) a.setAttribute("aria-current", "page"); else a.removeAttribute("aria-current");
  }
}
function navHosts(o, now) {
  $("nav-hosts").replaceChildren(...o.hosts.map((h) => {
    const look = hostLook(h, now), t = h.state ? sumLoad([h]) : null;
    const a = el("a", { class: "nav" + (h.status === "ok" || h.status === "lost" ? "" : " dim"), href: hostHref(h.name), title: look[1] },
      dot(look[0]), el("span", { class: h.status === "lost" ? "bad" : "" }, h.name), el("span", { class: "n" }, t && t.running ? t.running : ""));
    a.dataset.host = h.name;
    return a;
  }));
  markNav(route());
}
// The footer links to the project's website, or for a fork or mirror to its own source.
const ownSource = "https://github.com/coolcow/arsch", website = "https://arsch.dev/";
function projectLink(url) {
  if (url === ownSource) return [el("a", { href: website, target: "_blank", rel: "noopener" }, "Project website")];
  return /^https?:\/\//.test(url || "") ? [el("a", { href: url, target: "_blank", rel: "noopener" }, "Source")] : [];
}
// Non-empty parts with a dot between them.
const sep = (parts) => parts.filter(Boolean).flatMap((x, i) => i ? [el("span", { class: "sep", "aria-hidden": "true" }, "·"), x] : [x]);
function render(o) {
  o.hosts = o.hosts || [];
  const now = new Date(o.time).getTime();
  $("demo").hidden = !o.demo;
  const versions = [...new Set(o.hosts.map((h) => h.state && h.state.version).filter((v) => v && v !== o.version))];
  $("foot").replaceChildren(...sep([el("span", { class: "ver" }, "arsch " + (o.version || "?")),
    versions.length ? "nodes on " + versions.join(", ") : "", ...projectLink(o.projectUrl),
    el("a", { href: "https://www.apache.org/licenses/LICENSE-2.0", target: "_blank", rel: "noopener" }, "Apache License 2.0")]));
  $("stamp").textContent = fmtTime.format(new Date(o.time)) + (live ? " · live" : " · every " + o.refreshSeconds + " s");
  $("stamp").classList.toggle("live", live);
  $("stamp").title = live ? "the server sends every change at once" : "no live connection: the page asks the server every " + o.refreshSeconds + " s";
  // Drop a lens on nodes that are gone.
  if ([...lens].some((n) => !o.hosts.some((h) => h.name === n))) { const keep = [...lens].filter((n) => o.hosts.some((h) => h.name === n)); lens.clear(); keep.forEach((n) => lens.add(n)); }
  const events = [];
  for (const h of o.hosts) for (const e of (h.state && h.state.events) || []) events.push({ host: h.name, e });
  events.sort((a, b) => new Date(b.e.time) - new Date(a.e.time));
  const jobs = jobsOf(o, now, now - prefs.hours * 3600e3);
  navHosts(o, now);
  followUpdateAll(o);
  const waitingNow = jobs.filter((j) => j.state === "waiting").reduce((n, j) => n + (j.count || 1), 0);
  $("n-flow").textContent = waitingNow ? waitingNow + " waiting" : "";
  const sv = o.services || {};
  const needs = (sv.updater && sv.updater.available && sv.updater.newer) || o.hosts.some((h) => h.state && behind(h.state, o)) || (sv.coordinator && sv.coordinator.reachable === false);
  $("n-settings").textContent = needs ? "●" : "";

  // The overrides in force: from the file itself when the page may change it, else as the hosts
  // report them.
  const prio = new Map();
  const editable = o.overrides && fileOverrides !== null;
  if (editable) for (const p of fileOverrides) prio.set(p.id, p);
  else for (const h of o.hosts || []) if (h.status === "ok") for (const p of (h.state && h.state.overrides) || []) if (new Date(p.until).getTime() > now) prio.set(p.id, p);
  $("prio-new").hidden = !o.overrides;
  if (o.overrides) formChoices(o);
  $("prio").replaceChildren(prio.size === 0 ? el("div", { class: "empty" }, overridesError || "No override in force.") : el("table", {},
    el("thead", {}, el("tr", {}, el("th", {}, "Override"), el("th", {}, "for"), el("th", {}, "effect"), el("th", {}, "until"),
      el("th", { class: "hide-s" }, "by"), el("th", {}, "why"), editable ? el("th", {}, "") : "")),
    el("tbody", {}, [...prio.values()].map((p) => el("tr", {},
      el("td", {}, el("b", {}, p.id)), el("td", {}, [...(p.classes || []), ...(p.repos || [])].join(", ") || "all classes", (p.hosts || []).length ? " on " + p.hosts.join(", ") : ""),
      el("td", {}, [p.priority != null ? "priority " + p.priority : "", p.exclusive ? "exclusive" : "", p.pause ? "paused" : ""].filter(Boolean).join(", ")),
      el("td", { class: "num" }, fmtHM.format(new Date(p.until)) + " (" + dur(new Date(p.until).getTime() - now) + " left)"),
      el("td", { class: "hide-s" }, p.by), el("td", {}, p.why), editable ? el("td", {}, endButton(p.id)) : "")))));

  const r = route();
  if (r.view === "dashboard") dashboardView(o, now, jobs, events);
  if (r.view === "flow") flowView(o, now, jobs, events);
  if (r.view === "settings") settingsView(o, now, r.tab || "install", r.host || (o.hosts[0] && o.hosts[0].name));
}

// The classes of one node: what runs and waits, how urgent, why jobs wait, and how the runners
// are hardened (anything but the preset standard stands out, so that an exception is seen).
function classTable(classes) {
  if (!classes.length) return el("div", { class: "empty" }, "This node offers no class.");
  return el("div", { class: "scroll" }, el("table", { class: "tight" },
    el("thead", {}, el("tr", {}, el("th", {}, "Class"), el("th", { class: "num" }, "Running"), el("th", { class: "num" }, "Waiting"), el("th", { class: "num" }, "Priority"),
      el("th", {}, "Jobs from"), el("th", {}, "Hardening"), el("th", {}, "Now"))),
    el("tbody", {}, ...classes.map((c) => el("tr", {},
      el("td", {}, el("b", {}, c.name), el("div", { class: "sm" }, c.repo, c.actionsCache ? el("span", { class: "pill", title: "keeps its Actions cache on the node" }, "cache") : "")),
      el("td", { class: "num" }, c.busy + " / " + c.runners),
      el("td", { class: "num" + (c.waiting ? " warn" : "") }, String(c.waiting || 0)),
      el("td", { class: "num" }, prioText(c)),
      el("td", {}, c.coordinated ? "coordinator" : "GitHub"),
      el("td", c.hardening && c.hardening.replace(/, no LAN.*$/, "") !== "standard" ? { class: "warn", title: "departs from the preset standard" } : {}, el("span", {}, c.hardening || "—",
        c.docker ? el("span", { class: c.docker === "privileged" ? "warn" : "small", title: c.docker === "privileged" ? "the job's Docker daemon is root on the node" : "every runner has a Docker daemon of its own" }, " · own Docker, " + c.docker) : "")),
      el("td", { class: "sm2" + (c.offline ? " bad" : "") }, c.offline ? "no connection to GitHub" + (c.offline.reason ? ": " + c.offline.reason : "") : reason(c) || (c.busy ? "running" : "idle") + warmText(c)))))));
}
// ---- Job statistics: what the jobs of each class waited, ran and used, and what to reserve ----
// (docs/job-statistics.md). Every node keeps its own jobs; the page shows them per node.
const secs = (sp) => sp ? dur(sp.p50 * 1000) + " · " + dur(sp.p90 * 1000) : "–";
const fmtDate = new Intl.DateTimeFormat(undefined, { month: "short", day: "numeric" });
// gb2: memory as set in steps of 256 MB (1.25 GB).
const gb2 = (mb) => (mb / 1024).toLocaleString(undefined, { maximumFractionDigits: 2 }) + " GB";
const cores = (v) => one(v);
// suggestText says what a node's jobs suggest to reserve for a class, against what it reserves.
function suggestText(c, js) {
  const g = js.suggestion;
  if (!g) return el("span", { class: "sm2" }, "after " + 10 + " measured jobs (" + js.measured + " so far)");
  const parts = [], why = [];
  const arrow = (from, to, f) => el("span", { class: to < from ? "ok" : "warn" }, f(from) + " → " + f(to));
  if (g.weight !== c.weight) { parts.push(["CPU ", arrow(c.weight, g.weight, String)]); why.push(g.weightWhy); }
  const mem = c.memoryMB || 0;
  if (mem && g.memoryMB !== mem) { parts.push(["RAM ", arrow(mem, g.memoryMB, gb2)]); why.push(g.memoryWhy); }
  if (!parts.length) return el("div", { class: "ok", title: g.weightWhy + ". " + g.memoryWhy + "." }, "✓ fits as reserved");
  return el("div", { class: "sug" }, el("div", {}, ...parts.flatMap((p, i) => i ? [" · ", ...p] : p)), ...why.map((w) => el("div", { class: "sm" }, w)));
}
// jobStatsTable: one line per class and node with the jobs the node kept.
function jobStatsTable(hosts, several) {
  const rows = [];
  for (const h of hosts) for (const c of h.state.classes || []) if (c.jobStats) rows.push({ node: h.name, c, js: c.jobStats });
  if (!rows.length) return el("div", { class: "empty" }, "No job has ended here yet. Every node keeps its jobs and measures what they use.");
  rows.sort((a, b) => a.c.name.localeCompare(b.c.name) || a.node.localeCompare(b.node));
  return el("div", { class: "scroll" }, el("table", { class: "tight js" },
    el("thead", {}, el("tr", {}, el("th", {}, "Class"), el("th", { class: "num" }, "Jobs"), el("th", { class: "num", title: "median · 9 of 10 jobs waited less" }, "Waited"),
      el("th", { class: "num", title: "median · 9 of 10 jobs ran shorter" }, "Ran"), el("th", { class: "num", title: "cores used on the mean · at the peak, by 9 of 10 jobs" }, "CPU"),
      el("th", { class: "num", title: "95 % of jobs stay below · the highest; without the page cache" }, "RAM"), el("th", {}, "Suggested"))),
    el("tbody", {}, ...rows.map(({ node, c, js }) => el("tr", {},
      el("td", {}, el("b", {}, c.name), el("div", { class: "sm" }, several ? node : "", several ? " · " : "", "since " + fmtDate.format(new Date(js.since)))),
      el("td", { class: "num" }, String(js.jobs), js.failed ? el("div", { class: "sm" }, js.failed + " failed") : ""),
      el("td", { class: "num" }, secs(js.waitSeconds)),
      el("td", { class: "num" }, secs(js.durationSeconds)),
      el("td", { class: "num" }, js.cpuMean ? cores(js.cpuMean.p90) + " · " + cores(js.cpuMax.p90) : "–", el("div", { class: "sm" }, "of " + c.weight + (c.weight === 1 ? " core" : " cores"))),
      el("td", { class: "num" + (js.oomJobs ? " warn" : "") }, js.memoryMB ? gb(js.memoryMB.p95) + " · " + gb(js.memoryMB.max) : "–",
        el("div", { class: "sm" + (js.oomJobs ? " warn" : "") }, js.oomJobs ? js.oomJobs + " ran out of memory" : c.memoryMB ? "of " + gb(c.memoryMB) : "")),
      el("td", { class: "sm2" }, suggestText(c, js)))))));
}
function jobStatsCard(hosts, several) {
  return card("Jobs and reservations · last 30 days", el("span", {}, "What the jobs of each class waited, how long they ran and what they used, " +
    (several ? "per node" : "on this node") + ", and what to reserve per runner for them. Nothing changes by itself" +
    (cfgOn ? ": set the class in " : ". "), cfgOn ? [el("a", { href: "#settings/classes" }, "Settings › Shared classes"), ". "] : "",
  el("a", { href: ownSource + "/blob/main/docs/job-statistics.md", target: "_blank", rel: "noopener" }, "how it is measured")), jobStatsTable(hosts, several));
}
// measuredFor sums up what every node's jobs suggest for a class: the larger weight and memory,
// as the class must fit on each of them; null before a node made a suggestion.
function measuredFor(name) {
  let g = null, jobs = 0;
  for (const h of (last && last.hosts) || []) for (const c of (h.state && h.state.classes) || []) {
    const s = c.name === name && c.jobStats && c.jobStats.suggestion;
    if (!s) continue;
    jobs += c.jobStats.measured;
    g = g ? { weight: Math.max(g.weight, s.weight), memoryMB: Math.max(g.memoryMB, s.memoryMB) } : { weight: s.weight, memoryMB: s.memoryMB };
  }
  return g && Object.assign(g, { jobs });
}
const measuredPill = (now, want, f, jobs) => now === want ? "" : el("span", { class: "pill " + (want > now ? "warn" : "ok"), title: "what " + jobs + " measured jobs suggest (Job flow)" }, "→ " + f(want));
// warmText says how many idle runners of a class wait for its next jobs.
function warmText(c) {
  if (!c.warm) return "";
  return " · " + (c.idle || 0) + " of " + c.warm + " warm";
}
// The decision log, newest first: the first 15, all on request.
function eventTable(events, withHost, key) {
  const all = expanded.has(key), shown = events.slice(0, all ? 500 : 15);
  if (!shown.length) return el("div", { class: "empty" }, "No decisions yet.");
  const more = events.length > 15 ? el("button", { type: "button", class: "lnk more2" }, all ? "show the newest 15" : "show all " + events.length) : "";
  if (more) more.onclick = () => { if (all) expanded.delete(key); else expanded.add(key); keepExpanded(); render(last); };
  return el("div", {}, el("table", { class: "evt" },
    el("thead", {}, el("tr", {}, el("th", {}, "Time"), withHost ? el("th", {}, "Node") : "", el("th", {}, "Class"), el("th", {}, "What"))),
    el("tbody", {}, shown.map(({ host, e }) => el("tr", {},
      el("td", { class: "num" }, fmtTime.format(new Date(e.time))), withHost ? el("td", {}, el("a", { href: hostHref(host) }, host)) : "",
      el("td", {}, e.class ? clsTag(e.class) : ""),
      el("td", {}, el("span", { class: "kind " + e.kind + (e.kind === "job-finish" ? " " + jobResult(e).toLowerCase() : "") }, eventLabel(e)), " ", eventText(e)))))), more);
}
// The override form (api.pageOverrides in view.json): the page sets and ends overrides of the
// file the hosts read, with the rules of the REST API. The hosts follow within about a minute.
let fileOverrides = null, overridesError = "";
async function failure(r) {
  try { const b = await r.json(); return (b.error && b.error.message) || "HTTP " + r.status; } catch (_) { return "HTTP " + r.status; }
}
async function loadOverrides() {
  try {
    const r = await fetch("api/overrides", { cache: "no-store" });
    if (!r.ok) throw new Error(await failure(r));
    fileOverrides = (await r.json()).overrides || [];
    overridesError = "";
  } catch (err) { fileOverrides = null; overridesError = "The override file could not be read: " + err.message; }
}
const change = (method, id, body) => fetch("api/overrides/" + encodeURIComponent(id), {
  method, headers: { "X-Requested-By": "overview", "Content-Type": "application/json" }, body: body ? JSON.stringify(body) : undefined });
function endButton(id) {
  const b = el("button", { type: "button", class: "pend", title: "end this override now" }, "End");
  b.onclick = async () => {
    b.disabled = true;
    try {
      const r = await change("DELETE", id);
      if (!r.ok && r.status !== 404) throw new Error(await failure(r));
      await loadOverrides();
      if (last) render(last);
    } catch (err) { b.disabled = false; b.textContent = "End failed, retry"; b.title = err.message; }
  };
  return b;
}
// formChoices offers the classes and hosts the page knows; ticks survive the refresh.
function formChoices(o) {
  const classes = new Set(), hosts = [];
  for (const h of o.hosts) {
    hosts.push(h.name);
    for (const c of (h.state && h.state.classes) || []) classes.add(c.name);
  }
  for (const [id, names] of [["pf-classes", [...classes].sort()], ["pf-hosts", hosts.sort()]]) {
    const box = $(id), key = names.join("\n");
    if (box.dataset.names === key) continue;
    const ticked = new Set([...box.querySelectorAll("input:checked")].map((i) => i.value));
    box.dataset.names = key;
    box.replaceChildren(...names.map((n) => {
      const i = el("input", { type: "checkbox", value: n });
      i.checked = ticked.has(n);
      return el("label", {}, i, " " + n);
    }));
  }
}
try { $("pf-by").value = localStorage.getItem("overview.by") || ""; } catch (_) { /* no storage */ }
$("prio-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const f = $("prio-form"), msg = $("pf-msg"), submit = f.querySelector("button[type=submit]");
  const ticked = (id) => [...$(id).querySelectorAll("input:checked")].map((i) => i.value);
  const effect = f.querySelector("input[name=effect]:checked").value;
  const body = { classes: ticked("pf-classes"), hosts: ticked("pf-hosts"), duration: $("pf-duration").value,
    why: $("pf-why").value.trim(), by: $("pf-by").value.trim() };
  if (effect === "priority") body.priority = Number($("pf-priority").value);
  else body[effect] = true;
  try { localStorage.setItem("overview.by", body.by); } catch (_) { /* not kept */ }
  submit.disabled = true;
  msg.className = "small";
  msg.textContent = "saving …";
  try {
    const r = await change("PUT", "page-" + Date.now().toString(36), body);
    if (!r.ok) throw new Error(await failure(r));
    $("pf-why").value = "";
    msg.textContent = "Set. The hosts follow within about a minute.";
    await loadOverrides();
    if (last) render(last);
  } catch (err) {
    msg.className = "small bad";
    msg.textContent = "Not set: " + err.message;
  } finally { submit.disabled = false; }
});
// ---- Settings: the configuration the coordinator keeps (api.pageConfig in view.json) ----
// A node's page has a Settings tab with a form for the node and its classes; the coordinator's
// page has the shared classes and adds nodes. Every change goes through the REST API's rules;
// a node follows within about a minute and its running jobs keep running.
const cfgApi = (path, method, body) => fetch("api/config/" + path, { method: method || "GET", cache: "no-store",
  headers: method ? { "X-Requested-By": "overview", "Content-Type": "application/json" } : {}, body: body ? JSON.stringify(body) : undefined });
let cfgOn = false, cfgHosts = null, cfgShared = [];
async function cfgLists() {
  const [h, c] = await Promise.all([cfgApi("hosts"), cfgApi("classes")]);
  if (!h.ok) throw new Error(await failure(h));
  if (!c.ok) throw new Error(await failure(c));
  cfgHosts = (await h.json()).hosts || [];
  cfgShared = ((await c.json()).document.classes || []).map((k) => k.name);
}
const clone = (v) => JSON.parse(JSON.stringify(v == null ? {} : v));
const lines = (v) => String(v || "").split("\n").map((x) => x.trim()).filter(Boolean);
const words = (v) => String(v || "").split(/[\s,]+/).map((x) => x.trim()).filter(Boolean);
// field is a labelled input that writes into obj[key] (a dotted path below obj); empty or 0
// removes the key, so the document keeps only what is set.
function field(obj, key, label, opts) {
  const o = opts || {};
  const path = key.split("."), last = path.pop();
  const at = (make) => { let x = obj; for (const k of path) { if (!x[k]) { if (!make) return null; x[k] = {}; } x = x[k]; } return x; };
  const cur = (at(false) || {})[last];
  let input;
  if (o.choices) {
    input = el("select", {}, ...o.choices.map(([v, t]) => el("option", { value: v }, t)));
    input.value = cur == null ? "" : String(cur);
  } else if (o.kind === "bool") {
    input = el("input", { type: "checkbox" });
    input.checked = !!cur;
  } else if (o.kind === "lines" || o.kind === "env") {
    input = el("textarea", { rows: "3", spellcheck: "false", placeholder: o.placeholder || "" });
    input.value = o.kind === "env" ? Object.entries(cur || {}).map(([k, v]) => k + "=" + v).join("\n") : (cur || []).join("\n");
  } else {
    input = el("input", { type: o.kind === "number" ? "number" : "text", min: "0", step: o.step || "1", placeholder: o.placeholder || "", spellcheck: "false" });
    input.value = o.kind === "words" ? (cur || []).join(", ") : cur == null || cur === 0 ? "" : String(cur);
  }
  const write = () => {
    let v;
    if (o.kind === "bool") v = input.checked || undefined;
    else if (o.kind === "number") v = input.value === "" ? undefined : Number(input.value) || undefined;
    else if (o.kind === "words") { v = words(input.value); if (!v.length) v = undefined; }
    else if (o.kind === "lines") { v = lines(input.value); if (!v.length) v = undefined; }
    else if (o.kind === "env") {
      v = {};
      for (const l of lines(input.value)) { const i = l.indexOf("="); if (i > 0) v[l.slice(0, i).trim()] = l.slice(i + 1); }
      if (!Object.keys(v).length) v = undefined;
    } else v = input.value.trim() || undefined;
    if (o.map) v = o.map(v);
    const x = at(v !== undefined);
    if (x) { if (v === undefined) delete x[last]; else x[last] = v; }
    if (o.onchange) o.onchange();
  };
  input.addEventListener(o.kind === "bool" || o.choices ? "change" : "input", write);
  const lab = el("label", { class: (o.wide ? "w2" : "") + (o.kind === "bool" ? " chk" : "") },
    o.kind === "bool" ? [input, " " + label] : [label, input], o.hint ? el("span", { class: "hint2" }, o.hint) : "");
  return lab;
}
// The hardening of a class as one choice; anything beyond the presets stays in the JSON.
const hardeningChoices = [["", "standard (default)"], ["sudo", "standard, sudo allowed"], ["strict", "strict"], ["off", "off: Docker's defaults"]];
function hardeningField(c, onchange) {
  const h = (c.runner && c.runner.hardening) || {};
  const cur = h.preset === "strict" ? "strict" : h.preset === "off" ? "off" : h.sudo ? "sudo" : "";
  const sel = el("select", {}, ...hardeningChoices.map(([v, t]) => el("option", { value: v }, t)));
  sel.value = cur;
  sel.onchange = () => {
    c.runner = c.runner || {};
    const keep = { ...(c.runner.hardening || {}) };
    delete keep.preset; delete keep.sudo;
    if (sel.value === "sudo") keep.sudo = true; else if (sel.value) keep.preset = sel.value;
    if (Object.keys(keep).length) c.runner.hardening = keep; else delete c.runner.hardening;
    onchange();
  };
  return el("label", {}, "Hardening", sel, el("span", { class: "hint2" }, "what a job may do in its container"));
}
// Internet only ("lan": false in runner.hardening); lanAllow stays in the JSON and goes with it.
function lanField(c, onchange) {
  const box = el("input", { type: "checkbox" });
  box.checked = !!(c.runner && c.runner.hardening && c.runner.hardening["lan"] === false);
  box.onchange = () => {
    c.runner = c.runner || {};
    const h = { ...(c.runner.hardening || {}) };
    if (box.checked) h["lan"] = false; else { delete h["lan"]; delete h.lanAllow; }
    if (Object.keys(h).length) c.runner.hardening = h; else delete c.runner.hardening;
    onchange();
  };
  return el("label", { class: "chk", title: "no private address, not the node, not other containers; the node's caches and runner.hardening.lanAllow stay reachable" }, box, " internet only, no LAN");
}
// The Docker daemon of a class's runners as one choice (runner.docker); its other keys stay.
const dockerChoices = [["", "none"], ["rootless", "rootless"], ["privileged", "privileged (host access)"]];
function dockerField(c, onchange) {
  const d = c.runner && c.runner.docker;
  const sel = el("select", {}, ...dockerChoices.map(([v, t]) => el("option", { value: v }, t)));
  sel.value = d ? d.mode || "rootless" : "";
  sel.onchange = () => {
    c.runner = c.runner || {};
    if (!sel.value) delete c.runner.docker;
    else {
      // An image goes with its mode (docker:dind is no rootless one).
      const keep = { ...(c.runner.docker || {}) };
      if ((keep.mode || "rootless") !== sel.value) delete keep.image;
      delete keep.mode;
      if (sel.value === "privileged") keep.mode = "privileged";
      c.runner.docker = keep;
    }
    onchange();
  };
  return el("label", {}, "Docker for jobs", sel, el("span", { class: "hint2" }, "a daemon per runner, gone with the job"));
}
// How a class's runners start (runner.kind): a container, or the runner as a process on a
// Windows node (docs/windows.md), which has no image and counts as access to the node.
const kindChoices = [["", "container"], ["process", "Windows process"]];
function kindField(c, onchange) {
  const sel = el("select", {}, ...kindChoices.map(([v, t]) => el("option", { value: v }, t)));
  sel.value = (c.runner && c.runner.kind) || "";
  sel.onchange = () => {
    c.runner = c.runner || {};
    if (sel.value) c.runner.kind = sel.value; else delete c.runner.kind;
    onchange();
  };
  return el("label", {}, "Runs as", sel, el("span", { class: "hint2" }, "Windows process: no container, host access; private repositories only"));
}
// classProblems checks a class the way the coordinator will, as far as the page can.
function classProblems(c, all) {
  const p = [];
  if (!/^[a-z0-9][a-z0-9-]{0,40}$/.test(c.name || "")) p.push("name: lower case letters, digits and -");
  else if (all.filter((x) => x.name === c.name).length > 1) p.push("name: another class has it");
  if (!/^https:\/\/github\.com\/[\w.-]+\/[\w.-]+$/.test(c.repo || "")) p.push("repository: https://github.com/owner/repo");
  if (!(c.labels || []).length) p.push("labels: at least one, as in runs-on");
  const proc = c.runner && c.runner.kind === "process";
  if (!proc && !(c.runner && c.runner.image)) p.push("image: the runner image");
  if (proc && c.runner.image) p.push("image: a process class has none (runner.kind process)");
  if (proc && c.allowPublicRepository) p.push("a process class never runs a public repository's jobs");
  if (!proc && c.runner && c.runner.version) p.push("runner version: for process classes only");
  return p;
}
// classForm is the form of one class. hostAccess says whether the node allows volumes, devices
// and extra docker arguments (local, in its own host.json).
function classForm(c, all, changed) {
  const errs = el("div", { class: "err" });
  const check = () => { const p = classProblems(c, all); errs.replaceChildren(...p.map((x) => el("div", {}, x))); changed(); };
  const f = (key, label, opts) => field(c, key, label, { ...opts, onchange: check });
  const box = el("div", { class: "cf" },
    el("div", { class: "grid4" },
      f("name", "Name", { placeholder: "web-check" }),
      f("repo", "Repository", { wide: true, placeholder: "https://github.com/example-org/webapp" }),
      f("labels", "Labels", { kind: "words", placeholder: "self-hosted, linux", hint: "as in runs-on" }),
      f("runner.image", "Image", { wide: true, placeholder: "ghcr.io/actions/actions-runner:latest" }),
      f("weight", "CPU per runner", { kind: "number", placeholder: "1" }),
      f("memoryMB", "RAM per runner, MB", { kind: "number", step: "256", placeholder: "1024" }),
      f("priority", "Priority", { kind: "number", placeholder: "0", hint: "smaller starts first" }),
      f("max", "At most at once", { kind: "number", placeholder: "no limit" }),
      f("runner.burst", "may use idle cores (burst)", { kind: "bool" }),
      f("exclusive", "exclusive: others wait while it has jobs", { kind: "bool" }),
      f("warm", "Warm runners", { kind: "number", placeholder: "0", hint: "kept started for a quick job start; they give way to waiting jobs" }),
      f("actionsCache", "Actions cache on the node, where it has one", { kind: "bool" }),
      kindField(c, check),
      hardeningField(c, check),
      lanField(c, check),
      dockerField(c, check)),
    el("details", {}, el("summary", {}, "More: start, environment, aging, needs"),
      el("div", { class: "grid4" },
        f("runner.command", "Command", { kind: "lines", placeholder: "/home/runner/run.sh", hint: "one argument per line" }),
        f("runner.user", "User", { placeholder: "image default" }),
        f("runner.env", "Environment", { kind: "env", wide: true, placeholder: "KEY=value", hint: "one per line; no secrets: everyone with the settings reads them" }),
        f("agingMinutes", "Aging, minutes", { kind: "number", hint: "a waiting job gains a priority step this often" }),
        f("requires", "Needs", { kind: "words", placeholder: "gpu", hint: "node features, such as gpu" }),
        f("runner.gpus", "GPUs", { placeholder: "all" }),
        f("runner.version", "Runner version", { placeholder: "latest", hint: "process classes: the actions/runner release, such as 2.330.0" }))),
    el("details", {}, el("summary", {}, "Access to the node: volumes, devices, docker arguments"),
      el("p", { class: "small" }, "A class with any of these runs only on nodes whose own host.json allows it (coordinator.hostAccess); the coordinator cannot grant it."),
      el("div", { class: "grid4" },
        f("runner.volumes", "Volumes", { kind: "lines", placeholder: "/var/run/docker.sock:/var/run/docker.sock" }),
        f("runner.devices", "Devices", { kind: "lines", placeholder: "/dev/dri" }),
        f("runner.extraArgs", "docker run arguments", { kind: "lines", wide: true }))),
    errs);
  check();
  return box;
}
// classList shows the classes of a document as a table; one opens below its row to edit.
function classEditorList(doc, state, changed, coordinatedDefault) {
  const classes = doc.classes = doc.classes || [];
  const wrap = el("div", {});
  const draw = () => {
    const rows = [];
    classes.forEach((c, i) => {
      const open = state.open === i;
      const coord = c.coordinated == null ? coordinatedDefault : c.coordinated;
      const g = c.name && measuredFor(c.name);
      const tr = el("tr", { class: open ? "open" : "" },
        el("td", {}, el("b", {}, c.name || "(new class)")), el("td", {}, (c.repo || "").replace("https://github.com/", "")),
        el("td", {}, String(c.weight || 1) + (c.runner && c.runner.burst ? " · burst" : ""), g ? [" ", measuredPill(c.weight || 1, g.weight, String, g.jobs)] : ""),
        el("td", {}, (c.memoryMB || 1024) + " MB", g ? [" ", measuredPill(c.memoryMB || 1024, g.memoryMB, (v) => v + " MB", g.jobs)] : ""),
        el("td", {}, String(c.priority || 0)), el("td", {}, (c.max ? String(c.max) : "–") + (c.warm ? " · " + c.warm + " warm" : "")),
        el("td", {}, coordinatedDefault == null ? "" : coord ? "coordinator" : "own"));
      const b = el("button", { type: "button", class: "lnk" }, open ? "Close" : "Edit");
      b.onclick = () => { state.open = open ? -1 : i; draw(); };
      tr.append(el("td", { class: "r" }, b));
      rows.push(tr);
      const p = classProblems(c, classes);
      if (p.length && !open) rows.push(el("tr", { class: "warnrow" }, el("td", { colspan: "8" }, el("span", { class: "bad" }, c.name + ": " + p.join("; ")))));
      if (open) {
        const form = classForm(c, classes, () => { changed(); tr.children[0].firstChild.textContent = c.name || "(new class)"; });
        const del = el("button", { type: "button", class: "lnk bad" }, "Delete class");
        del.onclick = () => { classes.splice(i, 1); state.open = -1; draw(); changed(); };
        if (coordinatedDefault != null) {
          const sel = el("select", {}, el("option", { value: "" }, "as the node: " + (coordinatedDefault ? "from the coordinator" : "its own listener")),
            el("option", { value: "true" }, "from the coordinator"), el("option", { value: "false" }, "its own listener"));
          sel.value = c.coordinated == null ? "" : String(c.coordinated);
          sel.onchange = () => { if (sel.value === "") delete c.coordinated; else c.coordinated = sel.value === "true"; changed(); draw(); };
          form.querySelector(".grid4").append(el("label", {}, "Jobs come", sel));
        }
        form.append(el("div", { class: "del" }, del));
        rows.push(el("tr", { class: "formrow" }, el("td", { colspan: "8" }, form)));
      }
    });
    const add = el("button", { type: "button", class: "btn" }, "+ Add a class");
    add.onclick = () => {
      const base = classes.length ? clone(classes[classes.length - 1]) : { runner: {} };
      base.name = ""; delete base.coordinated;
      classes.push(base); state.open = classes.length - 1; draw(); changed();
    };
    wrap.replaceChildren(classes.length ? el("div", { class: "scroll" }, el("table", { class: "ct" },
      el("thead", {}, el("tr", {}, ...["Class", "Repository", "CPU", "RAM", "Priority", "Max", coordinatedDefault == null ? "" : "Jobs", ""].map((x) => el("th", {}, x)))),
      el("tbody", {}, ...rows))) : el("div", { class: "empty" }, "No classes here yet."), el("div", { class: "addrow" }, add));
  };
  draw();
  return wrap;
}
// preferenceCard: how much the coordinator prefers the node, on top of its measured speed
// (docs/coordinator.md "Faster nodes first"), for the node and for single classes.
const preferenceDoc = ownSource + "/blob/main/docs/coordinator.md#faster-nodes-first";
function preferenceCard(doc, name, coord, changed) {
  const h = last && (last.hosts || []).find((x) => x.name === name);
  const st = h && h.state, rel = st && speedOf(st, last);
  const measured = rel ? "This node measured itself at " + fmtX(rel) + " the speed of the average node per core." :
    "This node has not measured its speed yet; it does so when it is quiet, and counts as average until then.";
  const names = [...(doc.classes || []).map((c) => c.name).filter(Boolean), ...((doc.catalog && doc.catalog.classes) || [])];
  const per = (doc.preference && doc.preference.classes) || {};
  const tidy = () => {
    const p = doc.preference || {};
    if (p.classes && !Object.keys(p.classes).length) delete p.classes;
    if (!Object.keys(p).length) delete doc.preference;
    changed();
  };
  const num = (value, placeholder, set) => {
    const i = el("input", { type: "number", min: "0", max: "100", step: "0.1", placeholder });
    i.value = value == null ? "" : String(value);
    i.disabled = !coord;
    i.oninput = () => { const v = i.value === "" ? undefined : Number(i.value); set(Number.isFinite(v) ? v : undefined); tidy(); };
    return i;
  };
  const nodeFactor = doc.preference && doc.preference.factor;
  const factor = num(nodeFactor, "1", (v) => {
    doc.preference = doc.preference || {};
    if (v === undefined) delete doc.preference.factor; else doc.preference.factor = v;
  });
  const rows = names.map((n) => el("label", {}, n, num(per[n], nodeFactor == null ? "as the node" : "as the node: " + nodeFactor, (v) => {
    doc.preference = doc.preference || {};
    const c = doc.preference.classes = doc.preference.classes || {};
    if (v === undefined) delete c[n]; else c[n] = v;
  })));
  return el("section", { class: "card fs" }, el("div", { class: "fh" }, el("h2", {}, "Preference"),
    el("a", { href: preferenceDoc, target: "_blank", rel: "noopener" }, "how the coordinator picks")),
  el("p", { class: "small" }, coord ?
    "When several nodes could start a job at once, the coordinator gives it to the one with the highest speed × free places. " + measured :
    "Only for nodes that take their jobs from the coordinator. Without it, GitHub picks the node."),
  el("div", { class: "grid4" }, el("label", {}, "Factor for the whole node", factor,
    el("span", { class: "hint2" }, "1: by measured speed · 2: prefer · 0.5: less · 0: only as a reserve")), ...rows),
  names.length ? el("p", { class: "small" }, "A factor per class replaces the node's for that class: higher for jobs that run better here than the CPU says (fast disk, much memory, a warm cache). To keep room for other work on the node, use “Keep free” above.") : "");
}
// cfgEditor edits one document (a node's configuration, or the shared classes) and saves it.
function cfgEditor(box, path, isHost, title) {
  let saved = null, doc = null;
  const state = { open: -1 };
  const msg = el("span", { class: "small", role: "status" });
  const chg = el("span", { class: "chg" });
  const save = el("button", { type: "button", class: "prim" }, "Check and save");
  const discard = el("button", { type: "button", class: "btn" }, "Discard");
  const bar = el("div", { class: "savebar card" }, chg, msg, discard, save);
  const raw = el("textarea", { rows: "14", spellcheck: "false", "aria-label": "Configuration as JSON" });
  const hist = el("div", { class: "small" });
  const body = el("div", {});
  const changed = () => {
    const a = JSON.stringify(doc), dirty = a !== JSON.stringify(saved);
    const bad = (doc.classes || []).some((c) => classProblems(c, doc.classes).length);
    chg.textContent = dirty ? "Not saved yet" : "Saved";
    chg.className = "chg" + (dirty ? " warn" : "");
    save.disabled = !dirty || bad;
    discard.disabled = !dirty;
    if (bad) { msg.className = "small bad"; msg.textContent = "Fix the classes marked red first."; } else if (msg.classList.contains("bad")) msg.textContent = "";
    if (document.activeElement !== raw) raw.value = JSON.stringify(doc, null, 2);
  };
  const draw = () => {
    const parts = [];
    if (isHost) {
      const coord = !!doc.coordinated;
      parts.push(el("section", { class: "card fs" }, el("div", { class: "fh" }, el("h2", {}, "Node")),
        el("div", { class: "grid4" },
          field(doc, "reserveCpus", "Keep free, CPU", { kind: "number", onchange: changed, hint: "for the node itself" }),
          field(doc, "reserveMemoryMB", "Keep free, MB", { kind: "number", step: "256", onchange: changed }),
          field(doc, "offerCpus", "Offer at most, CPU", { kind: "number", onchange: changed, hint: "empty: all the rest" }),
          field(doc, "offerMemoryMB", "Offer at most, MB", { kind: "number", step: "256", onchange: changed }),
          field(doc, "lifetime", "Lifetime", { choices: [["", "permanent: a server"], ["temporary", "temporary: comes and goes"]], onchange: changed }),
          field(doc, "update.auto", "updates itself to the overview's version", { kind: "bool", onchange: changed }),
          field(doc, "coordinated", "takes its jobs from the coordinator", { kind: "bool", onchange: () => { changed(); draw(); } })),
        el("p", { class: "small" }, "Set once on the node itself, not here: the overview's address, the node's token, whether classes may reach into the node (volumes, devices), its Actions and image caches and its disk guard.")));
      parts.push(preferenceCard(doc, decodeURIComponent(path.split("/").pop()), coord, changed));
      if (cfgShared.length) {
        const used = new Set((doc.catalog && doc.catalog.classes) || []);
        parts.push(el("section", { class: "card fs" }, el("div", { class: "fh" }, el("h2", {}, "Shared classes"), el("a", { href: "#coordinator" }, "edit them")),
          el("div", { class: "choices" }, ...cfgShared.map((n) => {
            const i = el("input", { type: "checkbox", value: n });
            i.checked = used.has(n);
            i.onchange = () => {
              const names = cfgShared.filter((x) => x === n ? i.checked : used.has(x));
              used.clear(); names.forEach((x) => used.add(x));
              if (names.length) doc.catalog = { ...(doc.catalog || {}), classes: names }; else delete doc.catalog;
              changed();
            };
            return el("label", {}, i, " " + n);
          }))));
      }
      parts.push(el("section", { class: "card fs" }, el("div", { class: "fh" }, el("h2", {}, cfgShared.length ? "Classes of this node alone" : "Classes")),
        classEditorList(doc, state, changed, coord)));
    } else {
      parts.push(el("section", { class: "card fs" }, el("div", { class: "fh" }, el("h2", {}, title)),
        el("p", { class: "small" }, "Classes several nodes offer alike. Each node picks the ones it offers on its Settings tab."),
        classEditorList(doc, state, changed, null)));
    }
    parts.push(el("details", { class: "card fs raw" }, el("summary", {}, "JSON and earlier versions"), raw, el("h4", {}, "Earlier versions"), hist));
    body.replaceChildren(...parts);
    changed();
  };
  const load = async () => {
    msg.className = "small"; msg.textContent = "loading …";
    const r = await cfgApi(path);
    if (!r.ok) { msg.className = "small bad"; msg.textContent = await failure(r); return; }
    saved = (await r.json()).document || {};
    doc = clone(saved);
    msg.textContent = "";
    draw();
    const hr = await cfgApi(path + "/history");
    const versions = hr.ok ? (await hr.json()).versions : [];
    hist.replaceChildren(versions.length ? el("ul", {}, versions.map((v) => {
      const b = el("button", { type: "button", class: "lnk" }, "Load");
      b.onclick = () => { doc = clone(v.document); state.open = -1; draw(); msg.className = "small"; msg.textContent = "Loaded the version of " + fmtWD.format(new Date(v.at)) + ". Save to go back to it."; };
      return el("li", {}, (v.at && !v.at.startsWith("0001") ? fmtWD.format(new Date(v.at)) : "first version") + " by " + (v.by || "?") + " ", b);
    })) : "None yet.");
  };
  raw.oninput = () => {
    try { doc = JSON.parse(raw.value); msg.className = "small"; msg.textContent = ""; state.open = -1; draw(); }
    catch (err) { msg.className = "small bad"; msg.textContent = "Not JSON yet: " + err.message; save.disabled = true; }
  };
  discard.onclick = () => { doc = clone(saved); state.open = -1; draw(); msg.textContent = ""; };
  save.onclick = async () => {
    save.disabled = true; msg.className = "small"; msg.textContent = "checking and saving …";
    try {
      const r = await cfgApi(path, "PUT", { document: doc });
      if (!r.ok) throw new Error(await failure(r));
      saved = clone(doc);
      changed();
      msg.textContent = "Saved. " + (isHost ? "The node follows" : "The nodes that offer these classes follow") + " within about a minute; running jobs keep running.";
      await cfgLists();
    } catch (err) { msg.className = "small bad"; msg.textContent = "Not saved: " + err.message; changed(); save.disabled = false; }
  };
  box.replaceChildren(body, bar);
  load();
}
// The add form: a name, what to start from, then the two files for the new node.
function addForm() {
  const name = el("input", { required: "", pattern: "[a-z0-9][a-z0-9\\-]{0,40}", placeholder: "build-3" });
  const from = el("select", {}, el("option", { value: "" }, "only the shared classes"), ...(cfgHosts || []).map((n) => el("option", { value: n }, "a copy of " + n)));
  const msg = el("p", { class: "small", role: "status" }), out = el("div", { hidden: "" });
  const submit = el("button", { type: "submit", class: "prim" }, "Add");
  const f = el("form", { class: "card fs pform" }, el("div", { class: "fh" }, el("h2", {}, "Add a node")),
    el("div", { class: "frow nob" }, el("label", {}, "Name", name), el("label", {}, "Start from", from), submit), msg, out);
  f.onsubmit = async (e) => {
    e.preventDefault();
    const n = name.value.trim();
    msg.className = "small"; msg.textContent = "adding …"; out.hidden = true;
    try {
      let doc = { catalog: { classes: cfgShared } };
      if (from.value) {
        const r = await cfgApi("hosts/" + encodeURIComponent(from.value));
        if (!r.ok) throw new Error(await failure(r));
        doc = (await r.json()).document;
      }
      const exists = await cfgApi("hosts/" + encodeURIComponent(n));
      if (!exists.ok) {
        const r = await cfgApi("hosts/" + encodeURIComponent(n), "PUT", { document: doc });
        if (!r.ok) throw new Error(await failure(r));
      }
      const t = await cfgApi("hosts/" + encodeURIComponent(n) + "/token", "POST");
      if (!t.ok) throw new Error(await failure(t));
      const token = (await t.json()).token;
      const report = new URL("api/report", location.href).href;
      out.replaceChildren(
        el("p", { class: "small" }, "On the new node, next to compose.yml, write these two files, then run docker compose up -d. That is all the node needs: everything else is set here, on its Settings tab. The token is the same each time you add this name. viaOverview needs the GitHub App in the overview's view.json; without it, leave githubApp out and put a GITHUB_RUNNER_ACCESS_TOKEN into .env as well."),
        el("label", { class: "small" }, ".env"), el("pre", { class: "snip" }, "RUNNER_SCHEDULER_REPORT_TOKEN=" + token + "\n"),
        el("label", { class: "small" }, "host.json"), el("pre", { class: "snip" }, JSON.stringify({ name: n, report: { url: report }, githubApp: { viaOverview: true }, coordinator: { hostAccess: false } }, null, 2) + "\n"));
      out.hidden = false;
      msg.textContent = exists.ok ? n + " already had a configuration; it stays as it was." : "Added. Its configuration is on its Settings tab once it reports.";
      await cfgLists();
    } catch (err) { msg.className = "small bad"; msg.textContent = "Not added: " + err.message; }
  };
  return f;
}
// cfgOpen builds the form of the view shown, once per visit: the refresh of the page leaves it
// alone, so nothing typed is lost.
let cfgShown = "";
async function cfgOpen() {
  const r = route();
  if (r.view === "settings" && r.tab === "nodes" && !r.host && last && last.hosts.length) r.host = last.hosts[0].name;
  const key = r.view === "settings" && r.tab === "nodes" && r.host ? "host:" + r.host : r.view === "settings" && (r.tab === "classes" || r.tab === "add") ? r.tab : "";
  if (key === cfgShown) return;
  cfgShown = key;
  if (!key || !cfgOn) return;
  const box = key === "classes" ? $("s-classes") : key === "add" ? $("s-add") : $("s-nodecfg");
  try { await cfgLists(); } catch (err) { box.replaceChildren(el("div", { class: "empty bad" }, err.message)); return; }
  if (key === "add") box.replaceChildren(addForm());
  else if (key === "classes") cfgEditor(box, "classes", false, "Shared classes");
  else if (!cfgHosts.includes(r.host)) {
    box.replaceChildren(el("div", { class: "card fs" }, el("p", {}, r.host + " keeps its configuration in its own host.json, so it is changed on the node itself."),
      el("p", { class: "small" }, "To set it here, the node's host.json needs only its name, the overview's address and the coordinator key; the coordinator then keeps the rest. Its classes are handed over once, on its first start with that file.")));
  } else cfgEditor(box, "hosts/" + encodeURIComponent(r.host), true);
}
function cfgInit() {
  if (cfgOn) return;
  cfgOn = true;
  cfgShown = "";
  showView();
}
// What the viewer chose (the range of the graphs and bands, the colours), kept in this browser only.
const prefs = { hours: 1 };
try {
  const p = JSON.parse(localStorage.getItem("overview.prefs") || "{}");
  if ([1, 6, 24].includes(p.hours)) prefs.hours = p.hours;
} catch (_) { /* no storage: defaults */ }
function choose(v) {
  prefs.hours = v;
  try { localStorage.setItem("overview.prefs", JSON.stringify(prefs)); } catch (_) { /* not kept */ }
  for (const b of $("range").children) b.setAttribute("aria-pressed", String(b.dataset.v === String(v)));
}
// Day or night: the system's choice unless the viewer picked one here.
function theme(t) {
  if (t) document.documentElement.dataset.theme = t; else delete document.documentElement.dataset.theme;
  try { if (t) localStorage.setItem("overview.theme", t); else localStorage.removeItem("overview.theme"); } catch (_) { /* not kept */ }
  for (const b of $("theme").children) b.setAttribute("aria-pressed", String(b.dataset.t === t));
}
let savedTheme = "";
try { savedTheme = localStorage.getItem("overview.theme") || ""; } catch (_) { /* no storage */ }
theme(savedTheme === "light" || savedTheme === "dark" ? savedTheme : "");
$("theme").addEventListener("click", (e) => { const t = e.target.dataset && e.target.dataset.t; if (t != null) theme(t); });
let last = null, hist = null, histAt = 0;
// The graphs load in full when the range changes and every ten minutes. In between the page asks
// only for the points since its newest one, which replace that point (it was still filling) and
// extend the lines.
async function loadHistory(force) {
  const full = force || !hist || hist.hours !== prefs.hours || Date.now() - histAt > 600e3;
  if (full && !force && !hist && Date.now() - histAt < 55e3) return; // failed a moment ago
  let since = 0;
  if (!full) for (const pts of Object.values(hist.hosts || {})) if (pts.length) since = Math.max(since, pts[pts.length - 1].t);
  try {
    const r = await fetch("api/history?hours=" + prefs.hours + (since ? "&since=" + since : ""), { cache: "no-store" });
    if (!r.ok) throw new Error("HTTP " + r.status);
    const h = await r.json();
    if (!since || h.step !== hist.step) { hist = { ...h, hours: prefs.hours }; histAt = Date.now(); return; }
    const cut = Date.now() / 1000 - prefs.hours * 3600, hosts = { ...hist.hosts };
    for (const [n, pts] of Object.entries(h.hosts || {})) hosts[n] = (hosts[n] || []).filter((p) => p.t < since).concat(pts);
    for (const n in hosts) hosts[n] = hosts[n].filter((p) => p.t >= cut);
    hist = { ...hist, hosts };
  } catch (_) { if (full) { hist = null; histAt = Date.now(); } }
}
$("range").addEventListener("click", async (e) => {
  const v = e.target.dataset && Number(e.target.dataset.v);
  if (v) { choose(v); await loadHistory(true); if (last) render(last); }
});
choose(prefs.hours);
showView();
// ---- Live: the server tells of every change (GET /api/events), the page then loads ----
// The stream says only that something changed; the page loads what it shows as before. Without
// the stream (a proxy that cuts it, an older overview) the page asks every refreshSeconds, and
// with it still every half minute, so ages and silent nodes stay current.
let live = false, stream = null, heard = 0, pollTimer = 0;
function listen() {
  if (!window.EventSource) return;
  stream = new EventSource("api/events");
  stream.onopen = () => { live = true; heard = Date.now(); refresh(); };
  stream.addEventListener("change", () => { heard = Date.now(); refresh(); });
  stream.addEventListener("ping", () => { heard = Date.now(); });
  stream.onerror = () => {
    // The browser opens the stream again by itself, unless the server refused it.
    if (live) { live = false; refresh(); }
    if (stream && stream.readyState === EventSource.CLOSED) { stream = null; setTimeout(listen, 60e3); }
  };
}
// A stream that stays silent past two pings is dead, even if the browser has not noticed.
setInterval(() => {
  if (stream && live && Date.now() - heard > 60e3) { stream.close(); stream = null; live = false; refresh(); setTimeout(listen, 3e3); }
}, 15e3);
function poll() {
  clearTimeout(pollTimer);
  pollTimer = setTimeout(refresh, live ? 30e3 : ((last && last.refreshSeconds) || 10) * 1000);
}
// refresh loads the page data; while it does, further calls make it load once more after.
let loading = null, again = false;
function refresh() {
  if (loading) { again = true; return loading; }
  loading = (async () => {
    do { again = false; await load(); } while (again);
    loading = null;
    poll();
  })();
  return loading;
}
async function load() {
  try {
    const r = await fetch("api/hosts", { cache: "no-store" });
    if (!r.ok) throw new Error("HTTP " + r.status);
    const o = await r.json();
    await Promise.all([loadHistory(false), loadJournal()]);
    if (o.overrides) await loadOverrides();
    if (o.config) cfgInit();
    last = o;
    render(o);
  } catch (err) {
    $("stamp").textContent = "Request failed: " + err.message;
    $("stamp").classList.remove("live");
  }
}
refresh();
listen();
