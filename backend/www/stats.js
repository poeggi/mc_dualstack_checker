// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// Draws the finished periods the backend publishes under stats/, one file
// per kind of period: a bar chart of requests, unique clients or unique
// queried servers, split by IP version or by cache use (two switches pick;
// clients and servers by IP version only), with a scale, and a table. The
// data lists the newest period first; the chart shows it rightmost. Each
// chart spans as many periods as the backend keeps.
const KINDS = [
    ["minutes", "Last 60 minutes", 60], ["hours", "Last 48 hours", 48],
    ["days", "Last 30 days", 30], ["months", "Last 12 months", 12]
];

// The splits: CSS class, name, field of a period.
const SPLITS = {
    family: [["v4", "IPv4", "ipv4"], ["v6", "IPv6", "ipv6"]],
    cache: [["fresh", "Fresh", "fresh"], ["cached", "Cached", "cached"]]
};

function el(tag, cls, text) {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
}

const pad = (n) => String(n).padStart(2, "0");

// ago names the UTC day of d relative to today.
function ago(d) {
    const now = new Date();
    const n = Math.round((Date.UTC(now.getUTCFullYear(), now.getUTCMonth(), now.getUTCDate()) -
        Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate())) / 86400000);
    return n === 0 ? "Today" : n === 1 ? "Yesterday" : `${n} days ago`;
}

// label names a period by its start.
function label(kind, start) {
    const d = new Date(start);
    const ymd = `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
    const hm = `${pad(d.getUTCHours())}:${pad(d.getUTCMinutes())}`;
    if (kind === "minutes") return hm;
    if (kind === "hours") return `${ago(d)} ${hm}`;
    if (kind === "days") return ymd;
    return ymd.slice(0, 7);
}

// The number the charts show, "requests", "clients" or "servers", and the
// split, "family" or "cache".
let metric = "requests", split = "family";

// count is a period's number in field f ("ipv4" or "ipv6") of the shown
// metric. Servers are split by the family of their address, and periods
// from before servers were counted have none.
function count(r, f) {
    if (metric !== "servers") return r[f][metric];
    return r.servers ? r.servers[f] : 0;
}
const value = (r) => count(r, "ipv4") + count(r, "ipv6");

// shown is the split the charts show. Clients and servers are split by IP
// version only: a client counts as cached only when it got no fresh answer
// in a period, and a visitor's first check of a server is nearly always
// fresh; servers are counted once, cached or not.
const shown = () => (metric === "requests" ? split : "family");

// What the picked numbers mean, by metric and, for requests, split.
const EXPLAIN = {
    "requests family": "Requests: every check sent to the API. IPv4 and IPv6: how the visitor's browser connected to the API.",
    "requests cache": "Requests: every check sent to the API. Fresh: the server was asked. Cached: an answer from the last 60 seconds was reused.",
    "clients family": "Clients: distinct visitors, each an IPv4 address or an IPv6 /64, estimated. IPv4 and IPv6: how they connected to the API.",
    "servers family": "Queried servers: distinct addresses and ports the API asked, estimated. IPv4 and IPv6: the server's address."
};

// recorded tells whether a period is split by cache use; periods from
// before the split was counted are not.
const recorded = (r) => !!(r.fresh && r.cached);

// parts is a period's segments in split s.
function parts(r, s) {
    if (s === "cache" && !recorded(r)) return [["unrecorded", "Not recorded", value(r)]];
    return SPLITS[s].map(([cls, name, field]) => [
        cls,
        cls === "cached" && metric === "clients" ? "Cached only" : name,
        s === "family" ? count(r, field) : r[field][metric]
    ]);
}

// One box for all charts: the picked period's number in both splits, the
// chart's split first, absolute and in percent.
const tip = el("div", "tip");
tip.hidden = true;
document.body.appendChild(tip);

function showTip(kind, r, bar, touch) {
    const total = value(r);
    tip.textContent = "";
    tip.appendChild(el("div", "tip-head", label(kind, r.start)));
    const groups = metric === "requests" ? [split, split === "family" ? "cache" : "family"] : ["family"];
    for (const s of groups) {
        const group = el("div", "tip-group");
        for (const [cls, name, n] of parts(r, s)) {
            const line = el("div");
            line.appendChild(el("span", `key ${cls}`));
            const pct = total ? ` (${Math.round(n / total * 100)} %)` : "";
            line.appendChild(document.createTextNode(` ${name} ${n}${pct}`));
            group.appendChild(line);
        }
        tip.appendChild(group);
    }
    tip.hidden = false;
    // Beside the picked bar, level with the chart's top; on touch screens
    // above the chart, where the finger does not cover it.
    const b = bar.getBoundingClientRect(), w = tip.offsetWidth;
    const right = window.scrollX + document.documentElement.clientWidth - 8;
    let x = window.scrollX + b.right + 10, y = window.scrollY + b.top;
    if (touch) {
        x = window.scrollX + b.left + b.width / 2 - w / 2;
        y -= tip.offsetHeight + 8;
    }
    if (x + w > right) x = touch ? right - w : window.scrollX + b.left - w - 10;
    tip.style.left = `${Math.max(window.scrollX + 8, x)}px`;
    tip.style.top = `${Math.max(window.scrollY + 8, y)}px`;
}

let picked = null;
function unpick() {
    tip.hidden = true;
    if (!picked) return;
    picked.parentNode.classList.remove("picking");
    picked.classList.remove("picked");
    picked = null;
}

// nearest is the non-empty bar nearest to x, or -1; empty periods are
// skipped.
function nearest(bars, list, x) {
    let best = -1, dist = Infinity;
    Array.from(bars.children).forEach((bar, i) => {
        if (!value(list[i])) return;
        const b = bar.getBoundingClientRect();
        const d = Math.abs(x - (b.left + b.width / 2));
        if (d < dist) { dist = d; best = i; }
    });
    return best;
}

function pick(kind, bars, list, i, touch) {
    if (i < 0) { unpick(); return; }
    const bar = bars.children[i];
    if (bar !== picked) {
        unpick();
        picked = bar;
        bars.classList.add("picking");
        bar.classList.add("picked");
    }
    showTip(kind, list[i], bar, touch);
}

// A mouse picks by hovering. A finger picks by a tap and follows while it
// slides sideways; a tap on the picked bar closes it.
let sliding = false;
function listen(kind, bars, list) {
    bars.addEventListener("pointerdown", (e) => {
        const touch = e.pointerType !== "mouse", i = nearest(bars, list, e.clientX);
        if (touch && i >= 0 && bars.children[i] === picked) { unpick(); return; }
        sliding = touch;
        pick(kind, bars, list, i, touch);
    });
    bars.addEventListener("pointermove", (e) => {
        if (e.pointerType === "mouse" || sliding) pick(kind, bars, list, nearest(bars, list, e.clientX), e.pointerType !== "mouse");
    });
    bars.addEventListener("pointerleave", (e) => { if (e.pointerType === "mouse") unpick(); });
}

// scaleTop is the smallest of 1, 2 or 5 times a power of ten that is at
// least max.
function scaleTop(max) {
    const p = 10 ** Math.floor(Math.log10(Math.max(max, 1)));
    return [1, 2, 5, 10].map((m) => m * p).filter((v) => v >= max)[0];
}

function chart(kind, rows) {
    const top = scaleTop(Math.max(...rows.map(value)));
    // Screen readers get the numbers from the table.
    const c = el("div", "chart");
    c.setAttribute("aria-hidden", "true");
    const scale = el("div", "scale");
    for (const v of [top, top / 2, 0]) scale.appendChild(el("span", "", v % 1 ? "" : String(v)));
    c.appendChild(scale);
    const bars = el("div", "bars");
    const list = rows.slice().reverse();
    for (const r of list) {
        const bar = el("div", "bar");
        for (const [cls, , n] of parts(r, shown())) {
            const seg = el("div", cls);
            seg.style.height = `${n / top * 100}%`;
            bar.appendChild(seg);
        }
        bars.appendChild(bar);
    }
    listen(kind, bars, list);
    c.appendChild(bars);
    return c;
}

// table shows both numbers of the chart's split, or the servers.
function table(kind, rows) {
    const t = el("table"), head = el("tr");
    head.appendChild(el("th", "", ""));
    for (const [, name] of SPLITS[shown()]) {
        if (metric === "servers") {
            head.appendChild(el("th", "", `${name} servers`));
            continue;
        }
        head.appendChild(el("th", "", `${name} clients`));
        head.appendChild(el("th", "", `${name} requests`));
    }
    t.appendChild(head);
    for (const r of rows) {
        const tr = el("tr");
        tr.appendChild(el("th", "", label(kind, r.start))).scope = "row";
        for (const [, , field] of SPLITS[shown()]) {
            if (metric === "servers") {
                tr.appendChild(el("td", "", r.servers ? String(r.servers[field]) : "-"));
                continue;
            }
            const c = r[field];
            tr.appendChild(el("td", "", c ? String(c.clients) : "-"));
            tr.appendChild(el("td", "", c ? String(c.requests) : "-"));
        }
        t.appendChild(tr);
    }
    return t;
}

// before is the start of the period before the one starting at start.
function before(kind, start) {
    const d = new Date(start);
    if (kind === "minutes") return new Date(d - 60000);
    if (kind === "hours") return new Date(d - 3600000);
    if (kind === "days") return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() - 1));
    return new Date(Date.UTC(d.getUTCFullYear(), d.getUTCMonth() - 1, 1));
}

// padded is rows followed by empty older periods, n in all.
function padded(kind, rows, n) {
    const all = rows.slice();
    while (all.length < n) {
        all.push({
            start: before(kind, all[all.length - 1].start).toISOString(),
            ipv4: { requests: 0, clients: 0 }, ipv6: { requests: 0, clients: 0 }
        });
    }
    return all;
}

function fill(s, kind, rows) {
    if (!rows.length) {
        s.appendChild(el("p", "empty", "No finished period yet."));
        return;
    }
    const all = padded(kind, rows, spans[kind]);
    s.appendChild(chart(kind, all));
    const axis = el("div", "axis");
    axis.setAttribute("aria-hidden", "true");
    axis.appendChild(el("span", "", label(kind, all[all.length - 1].start)));
    axis.appendChild(el("span", "", label(kind, all[0].start)));
    s.appendChild(axis);
    const details = el("details");
    details.appendChild(el("summary", "", "Numbers"));
    details.appendChild(table(kind, rows));
    s.appendChild(details);
}

// A tap or click outside the charts and scrolling close the box. Taps on
// plain page areas do not reach a click handler in iOS Safari.
document.addEventListener("pointerdown", (e) => { if (!e.target.closest(".bars")) unpick(); });
document.addEventListener("pointerup", () => { sliding = false; });
document.addEventListener("pointercancel", () => { sliding = false; });
window.addEventListener("scroll", () => { if (!sliding) unpick(); });

const box = document.getElementById("stats");
box.textContent = "";
const sections = {}, loaded = {}, spans = {};

// legend shows the keys of the chart's split and what the numbers mean.
function legend() {
    for (const e of document.querySelectorAll(".legend-key")) e.hidden = e.dataset.view !== shown();
    document.getElementById("explain").textContent = EXPLAIN[`${metric} ${shown()}`];
}

// draw fills a section from the loaded data; the numbers table stays open
// when it was.
function draw(kind) {
    const s = sections[kind];
    let details = s.querySelector("details");
    const open = !!(details && details.open);
    while (s.children.length > 1) s.removeChild(s.lastChild);
    fill(s, kind, loaded[kind]);
    details = s.querySelector("details");
    if (details) details.open = open;
}

// load fetches a section's periods and draws them.
async function load(kind, s) {
    let data;
    try {
        const res = await fetch(`stats/${kind}.json`, { cache: "no-cache" });
        if (!res.ok) throw new Error(res.status);
        data = await res.json();
    } catch (e) {
        s.appendChild(el("p", "empty", "Not available."));
        return;
    }
    loaded[kind] = data.periods || [];
    draw(kind);
}

for (const [kind, title, span] of KINDS) {
    const s = el("section");
    s.appendChild(el("h2", "", title));
    box.appendChild(s);
    sections[kind] = s;
    spans[kind] = span;
    load(kind, s);
}

// switches marks the picked buttons. The split switch is off while clients
// or servers are shown; its pick comes back with requests.
function switches() {
    for (const b of document.querySelectorAll(".switch button")) {
        const on = b.dataset.metric ? b.dataset.metric === metric : b.dataset.view === shown();
        b.classList.toggle("on", on);
        b.setAttribute("aria-pressed", String(on));
        b.disabled = !!b.dataset.view && metric !== "requests";
    }
    document.querySelector(".by").classList.toggle("off", metric !== "requests");
}

function redraw() {
    unpick();
    switches();
    legend();
    Object.keys(loaded).forEach(draw);
}

for (const sw of document.querySelectorAll(".switch")) {
    const buttons = sw.querySelectorAll("button");
    for (const b of buttons) {
        b.addEventListener("click", () => {
            if (b.classList.contains("on")) return;
            for (const o of buttons) o.classList.toggle("on", o === b);
            if (b.dataset.metric) metric = b.dataset.metric;
            else split = b.dataset.view;
            redraw();
        });
    }
}
legend();
