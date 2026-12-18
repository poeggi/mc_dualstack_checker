// SPDX-License-Identifier: AGPL-3.0-or-later
"use strict";

// The backend's base URL ("" when none is configured) and the page's
// release, as the deploy wrote them into the page.
var apiBase = document.body.dataset.api || "";
var backendReady = apiBase !== "";
var pageVersion = document.body.dataset.version || "dev";
// Seconds the backend caches a probe result.
var CACHE_TTL = 60;
// Up to this age of the backend's copy, the page answers a probe itself:
// half the backend's cache time.
var REUSE_SECONDS = CACHE_TTL / 2;
// Milliseconds the page takes to give such an answer, so the check still
// shows its brief loading state.
var REUSE_DELAY_MS = 100;
// The web host's copy of the backend's health counts as current up to
// HOST_HEALTH_TTL seconds of age. An older copy is refreshed right after it
// is served, within HOST_REFRESH_MS.
var HOST_HEALTH_TTL = 7;
var HOST_REFRESH_MS = 6500;
// Milliseconds the page waits for the backend's answer to a probe. The
// backend answers within 12 s: a name lookup and a probe take at most 10 s.
var PROBE_TIMEOUT_MS = 12000;
// The editions, by their name in the API and in links, with their default
// ports. Each edition also needs an option in the page's edition menu.
// The IPv6 port defaults to the IPv4 port; Bedrock servers commonly listen
// on 19133 for IPv6, so that is the first IPv6 fallback. Java clients
// follow a name's SRV record at srv.port; the backend does the same. Java
// addresses may carry a connection ID (ids).
var EDITIONS = {
    bedrock: { v4: 19132, v6: 19133 },
    java: { v4: 25565, v6: 25565, srv: { port: 25565, record: "_minecraft._tcp." }, ids: true }
};
var DEFAULT_EDITION = "bedrock";

var $ = function (id) { return document.getElementById(id); };
var form = $("mcform");
var hostEl = $("f-host"), port4El = $("f-port4"), port6El = $("f-port6");
var editionEl = $("f-edition"), nofallbackEl = $("f-nofallback"), submitBtn = $("f-submit");

// -- Reload after a long time in background (iOS home screen app) --
(function () {
    var THRESHOLD = 15 * 60 * 1000;
    var hiddenAt = null;
    document.addEventListener("visibilitychange", function () {
        if (document.hidden) {
            hiddenAt = Date.now();
        } else {
            if (hiddenAt && (Date.now() - hiddenAt) > THRESHOLD) window.location.reload();
            hiddenAt = null;
        }
    });
})();

// -- Time-ago counter --------------------------------------------
var queriedAt = 0;
var cacheExpiry = 0; // epoch seconds until which a cached answer stays fresh, 0 = live

function timeAgo(ts) {
    var sec = Math.floor(Date.now() / 1000) - ts;
    if (sec < 5) return "just now";
    if (sec < 60) return ">" + sec + "s ago";
    var min = Math.floor(sec / 60);
    if (min < 60) return ">" + min + "m ago";
    var hr = Math.floor(min / 60);
    if (hr < 24) return ">" + hr + "h ago";
    return ">" + Math.floor(hr / 24) + "d ago";
}
function formatQueried(ts) {
    var now = new Date();
    var d = new Date(ts * 1000);
    var pad = function (n) { return String(n).padStart(2, "0"); };
    var time = pad(d.getHours()) + ":" + pad(d.getMinutes()) + ":" + pad(d.getSeconds());
    var nowDay = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    var qDay = new Date(d.getFullYear(), d.getMonth(), d.getDate());
    var diffDay = Math.round((nowDay - qDay) / 86400000);
    var dayLabel;
    if (diffDay === 0) dayLabel = "today";
    else if (diffDay === 1) dayLabel = "yesterday";
    else dayLabel = d.getFullYear() + "-" + pad(d.getMonth() + 1) + "-" + pad(d.getDate());
    return "Queried " + dayLabel + " " + time + " - " + timeAgo(ts);
}
function formatCacheExpiry(exp) {
    var sec = exp - Math.floor(Date.now() / 1000);
    if (sec <= 0) return "can refresh now";
    if (sec < 60) return "can refresh in " + sec + "s";
    var min = Math.floor(sec / 60), s = sec % 60;
    return "can refresh in " + min + "m" + (s ? " " + s + "s" : "");
}
function updateTimeAgo() {
    if (!queriedAt) return;
    $("time-ago").textContent = cacheExpiry ? "Cached - " + formatCacheExpiry(cacheExpiry) : formatQueried(queriedAt);
}
setInterval(updateTimeAgo, 1000);

// -- Form helpers ------------------------------------------------
// updatePlaceholders shows the edition's default port and address form.
function updatePlaceholders() {
    var ed = EDITIONS[editionEl.value];
    hostEl.placeholder = "e.g. " + (ed.ids ? "[$id@]example.com" : "mc.example.com");
    if (!port4El.value.trim()) port4El.placeholder = String(ed.v4);
    port6El.placeholder = port4El.value.trim() || "as IPv4";
}
editionEl.addEventListener("change", updatePlaceholders);
port4El.addEventListener("input", updatePlaceholders);

function validPort(val) {
    if (val === "") return true;
    var n = parseInt(val, 10);
    return !isNaN(n) && n >= 1 && n <= 65535 && String(n) === val;
}
function validatePortField(el) {
    el.classList.toggle("input-error", !validPort(el.value.trim()));
}
port4El.addEventListener("blur", function () { validatePortField(port4El); });
port6El.addEventListener("blur", function () { validatePortField(port6El); });

var checking = false;
var checkLabel = $("checking-indicator").querySelector(".checking-label");
function setBusy(busy) {
    checking = busy;
    submitBtn.classList.toggle("btn-active", busy);
    $("checking-indicator").hidden = !busy;
    updateSubmit();
}

// The Check button is greyed out while the host field is empty.
function updateSubmit() {
    submitBtn.disabled = checking || !hostEl.value.trim();
}
hostEl.addEventListener("input", updateSubmit);
hostEl.addEventListener("change", updateSubmit);

// showNotice shows msg in the notice box, red unless kind is "ok".
function showNotice(msg, kind) {
    var n = $("notice");
    n.className = "notice-" + (kind || "error");
    n.textContent = msg ? "\u26A0 " + msg : "";
    n.hidden = !msg;
}

// -- Query state <-> URL -----------------------------------------
function readForm() {
    return {
        host: hostEl.value.trim(),
        port4: port4El.value.trim(),
        port6: port6El.value.trim(),
        edition: editionEl.value,
        nofallback: nofallbackEl.checked
    };
}
function toParams(q) {
    var p = new URLSearchParams();
    p.set("host", q.host);
    if (q.port4 && +q.port4 !== EDITIONS[q.edition].v4) p.set("port4", q.port4);
    if (q.port6) p.set("port6", q.port6);
    if (q.edition !== DEFAULT_EDITION) p.set("edition", q.edition);
    if (q.nofallback) p.set("nofallback", "1");
    return p;
}
function fromParams(p) {
    var edition = Object.prototype.hasOwnProperty.call(EDITIONS, p.get("edition")) ? p.get("edition") : DEFAULT_EDITION;
    return {
        host: (p.get("host") || "").trim(),
        port4: p.get("port4") || p.get("port") || "",
        port6: p.get("port6") || "",
        edition: edition,
        nofallback: p.has("nofallback")
    };
}
function fillForm(q) {
    hostEl.value = q.host;
    port4El.value = q.port4;
    port6El.value = q.port6;
    editionEl.value = q.edition;
    nofallbackEl.checked = q.nofallback;
    updatePlaceholders();
    updateSubmit();
}

// -- API ---------------------------------------------------------
// Probes go straight to the backend at apiBase. An answer that takes
// longer than PROBE_TIMEOUT_MS counts as unreachable. Errors are thrown as
// { rateLimited, retry, message } | { unreachable } | { message }.
function api(endpoint, params) {
    var q = new URLSearchParams(params || {}).toString();
    var ctrl = new AbortController();
    var timer = setTimeout(function () { ctrl.abort(); }, PROBE_TIMEOUT_MS);
    return fetch(apiBase + "/" + endpoint + (q ? "?" + q : ""), { cache: "no-store", signal: ctrl.signal }).then(
        function (res) {
            // A body that is no JSON counts as empty; a timeout or a lost
            // connection while it is read counts as unreachable.
            return res.json().catch(function (e) {
                if (e instanceof SyntaxError) return {};
                clearTimeout(timer);
                throw { unreachable: true };
            }).then(function (body) {
                clearTimeout(timer);
                if (res.status === 429) throw { rateLimited: true, retry: parseInt(res.headers.get("Retry-After"), 10) || 10, message: body.error };
                if (!res.ok) throw { message: body.error || ("Request failed (" + res.status + ")") };
                return body;
            });
        },
        function () {
            clearTimeout(timer);
            throw { unreachable: true };
        }
    );
}

// -- Check orchestration -----------------------------------------
// The backend only resolves names and runs single probes. Everything
// else (literal IP handling, fallback order, per-family independence,
// the log) happens here.
var retryTimer = null;

function literalIP(host) {
    var h = host.replace(/^\[|\]$/g, "");
    var m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(h);
    if (m && m.slice(1).every(function (o) { return +o <= 255; })) return { family: 4, ip: h };
    if (h.indexOf(":") >= 0 && /^[0-9a-fA-F:.]+$/.test(h)) return { family: 6, ip: h };
    return null;
}

// Probes one family on the given ports in order and stops at the first
// answer. For a host name the first probe also resolves it on the backend;
// later ports reuse the address it returned. At the SRV port the name is
// sent again, so the backend can follow the record; after an SRV redirect
// no further port is tried, as clients try none.
function checkFamily(fam, target, ports, edition, log) {
    var family = "IPv" + fam, record = fam === 4 ? "A" : "AAAA";
    var srv = EDITIONS[edition].srv;
    var result = { state: "offline", ip: target.ip || "", ports_tried: [], statuses: [] };
    var lastPort = 0;
    function tryPort(i) {
        if (i >= ports.length) {
            if (result.rejected) {
                log.push("UNREACHABLE: " + family + " was rejected on the way");
                result.state = "unreachable";
            } else {
                log.push("OFFLINE: " + family + " no server on any port");
            }
            return result;
        }
        var port = ports[i];
        if (i > 0) log.push("Port " + lastPort + " failed, retrying port " + port);
        var byName = target.host && (!result.ip || (srv && port === srv.port));
        log.push("Checking " + family + ": " + (byName ? target.host : result.ip) + " port " + port);
        var params = { port: port, edition: edition };
        if (byName) params.family = fam; else params.ip = result.ip;
        if (target.host) params.host = target.host;
        if (target.id) params.id = target.id;
        return ping(params).then(function (r) {
            if (r.srv) {
                result.srv = r.srv;
                result.srv_record = srv.record + target.host;
                log.push("SRV " + result.srv_record + ": " + r.srv.host + " port " + r.srv.port);
            }
            var lookedUp = r.srv ? " for " + r.srv.host : "";
            if (r.state === "no_dns") {
                log.push("Resolved " + family + ": no " + record + " record" + lookedUp);
                return { state: "no_dns", reason: "No " + record + " record found" + lookedUp,
                    srv: result.srv, srv_record: result.srv_record };
            }
            if (r.state === "dns_error") {
                log.push("ERROR: " + family + " lookup failed" + lookedUp + ": " + (r.error || "unknown"));
                return { state: "dns_error", reason: record + " lookup failed" + lookedUp + " (" + (r.error || "error") + ")",
                    srv: result.srv, srv_record: result.srv_record };
            }
            if (r.ip && r.ip !== result.ip) {
                result.ip = r.ip;
                log.push("Resolved " + family + ": " + r.ip);
            }
            result.cached = r.cached; result.age_s = r.age_s;
            var probed = r.srv ? r.srv.port : port;
            lastPort = probed;
            result.ports_tried.push(probed);
            if (r.state === "online") {
                var how = (r.rtt_ms ? r.rtt_ms + "ms" : "") + (r.cached ? ", cached " + r.age_s + "s ago" : "");
                var via = r.info && TRANSPORTS[r.info.transport] ? " via " + TRANSPORTS[r.info.transport] : "";
                log.push("ONLINE: " + family + " responded on port " + probed + via + (how ? " (" + how.replace(/^, /, "") + ")" : ""));
                result.state = "online"; result.port = probed; result.info = r.info; result.rtt_ms = r.rtt_ms;
                return result;
            }
            if (r.state === "no_route") {
                log.push("ERROR: checker has no " + family + " connectivity: " + r.error);
                result.state = "no_route";
                result.reason = "The checker host has no " + family + " connectivity" + (r.error ? " (" + r.error + ")" : "");
                return result;
            }
            var reason = r.error || "no response";
            log.push(family + " port " + probed + ": " + reason);
            var transports = Object.keys(r.errors || {});
            if (transports.length > 1) transports.forEach(function (s) { log.push("  " + (TRANSPORTS[s] || s) + ": " + r.errors[s]); });
            result.statuses.push({ port: probed, text: reason.charAt(0).toUpperCase() + reason.slice(1) });
            if (r.state === "unreachable") result.rejected = true;
            return tryPort(r.srv ? ports.length : i + 1);
        });
    }
    return tryPort(0);
}

// -- Answer reuse --------------------------------------------------
// While the backend's copy of a probe answer is younger than
// REUSE_SECONDS, the page gives the answer the backend would give:
// marked cached, with the age it has by now. Answers are kept per browser
// tab, keyed by the request, so reloads reuse them too. Only the states
// the backend caches are kept.
var REUSE_PREFIX = "ping:";
var CACHED_STATES = { online: true, offline: true, unreachable: true, no_route: true };

function keptAge(kept, now) {
    return kept.r.age_s + Math.floor((now - kept.at) / 1000);
}
function ping(params) {
    var key = REUSE_PREFIX + new URLSearchParams(params).toString();
    try {
        var kept = JSON.parse(sessionStorage.getItem(key) || "null");
        if (kept) {
            var age = keptAge(kept, Date.now());
            if (age < REUSE_SECONDS) {
                kept.r.cached = true;
                kept.r.age_s = age;
                return new Promise(function (resolve) {
                    setTimeout(function () { resolve(kept.r); }, REUSE_DELAY_MS);
                });
            }
        }
    } catch (e) {}
    return api("ping", params).then(function (r) {
        if (CACHED_STATES[r.state]) keep(key, { at: Date.now(), r: r });
        return r;
    });
}
function keep(key, entry) {
    try {
        for (var i = sessionStorage.length - 1; i >= 0; i--) {
            var k = sessionStorage.key(i);
            if (k.indexOf(REUSE_PREFIX) !== 0) continue;
            var old = JSON.parse(sessionStorage.getItem(k) || "null");
            if (!old || keptAge(old, entry.at) >= REUSE_SECONDS) sessionStorage.removeItem(k);
        }
        sessionStorage.setItem(key, JSON.stringify(entry));
    } catch (e) {}
}

// hostHealth asks this host for its copy of the backend's health. It
// resolves to { up, data, known, current }: up when the web host reached
// the backend, known when a copy exists, current when the copy is at most
// HOST_HEALTH_TTL old.
function hostHealth() {
    return fetch("api/backend-health", { cache: "no-store" }).then(function (res) {
        var age = parseInt(res.headers.get("Age"), 10);
        return res.json().catch(function () { return {}; }).then(function (body) {
            return { up: res.ok && !!body.ok, data: body, known: !isNaN(age), current: age <= HOST_HEALTH_TTL };
        });
    }, function () {
        return { up: false, data: {}, known: false, current: true };
    });
}

// currentHealth is the web host's current view of the backend. When its
// copy is older, or there is none yet, it asks again once the web host has
// refreshed it.
function currentHealth() {
    return hostHealth().then(function (h) {
        if (h.current) return h;
        return new Promise(function (resolve) { setTimeout(resolve, HOST_REFRESH_MS); }).then(hostHealth);
    });
}

// showHealth puts the backend's version, or "API unavailable", into the
// footer, and warns when the backend has no IPv6.
function showHealth(h) {
    $("version").textContent = pageVersion + ", " + (h.up ? "API " + h.data.version : "API unavailable");
    var n = $("notice-backend");
    n.hidden = !(h.up && h.data.ipv6 === false);
    n.textContent = n.hidden ? "" : "\u26A0 Checker has no IPv6. IPv6 results are void.";
}

function runCheck(q) {
    if (retryTimer) {
        clearInterval(retryTimer); retryTimer = null;
        checkLabel.textContent = "Checking\u2026";
    }
    showNotice("");
    $("results").hidden = true;
    document.title = q.host + " - Minecraft Server Dualstack Checker";
    var edition = q.edition;
    // A connection ID comes first: id@host, split at the first @ as the
    // game does.
    var host = q.host, id = "", at = host.indexOf("@");
    if (at >= 0) {
        id = host.slice(0, at);
        host = host.slice(at + 1);
        if (!EDITIONS[edition].ids) { showNotice("Connection IDs (id@host) are for Java only."); return; }
        if (!host) { showNotice("A host name or IP address must follow the @."); return; }
    }
    if (!backendReady) {
        showNotice("No checker backend is configured yet. The check cannot run.");
        return;
    }
    setBusy(true);

    var defaults = EDITIONS[edition];
    var port4 = q.port4 ? parseInt(q.port4, 10) : defaults.v4;
    var port6 = q.port6 ? parseInt(q.port6, 10) : port4;
    // Probe order: the requested port, then the edition defaults (deduplicated).
    var portOrder = function (first, fallbacks) {
        return [first].concat(q.nofallback ? [] : fallbacks)
            .filter(function (p, i, a) { return a.indexOf(p) === i; });
    };
    var ports4 = portOrder(port4, [defaults.v4]);
    var ports6 = portOrder(port6, [defaults.v6, defaults.v4]);

    var startedAt = Math.floor(Date.now() / 1000);
    var log = [], log4 = [], log6 = [];
    var literal = literalIP(host);
    var target = literal ? { ip: literal.ip, id: id } : { host: host, id: id };
    var probe = function (fam, ports, famLog) {
        if (!literal || literal.family === fam) return checkFamily(fam, target, ports, edition, famLog);
        return { state: "omitted", reason: "Input is a literal IPv" + literal.family + " address" };
    };
    if (literal) log.push("Input is a literal IPv" + literal.family + " address, skipping DNS");
    if (id) log.push("Connection ID: " + id);

    Promise.all([probe(4, ports4, log4), probe(6, ports6, log6)]).then(function (both) {
        setBusy(false);
        render({ queried_at: startedAt, ipv4: both[0], ipv6: both[1], log: log.concat(log4, log6) });
    }).catch(function (err) {
        if (err && err.rateLimited) { startRetryCountdown(err.retry, err.message); return; }
        setBusy(false);
        if (err && err.unreachable) {
            // The web host's view of the API tells the two cases apart.
            currentHealth().then(function (h) {
                showNotice(h.up ? "The API is online, but your browser cannot reach it." : "API unavailable.");
            });
        } else {
            showNotice(err && err.message ? err.message : "Check failed.");
        }
    });
}

// reason is the limit the backend names, if it names one.
function startRetryCountdown(secs, reason) {
    var tick = function () {
        if (secs <= 0) {
            clearInterval(retryTimer); retryTimer = null;
            setBusy(false);
            checkLabel.textContent = "Checking\u2026";
            showNotice("OK - ready to try again.", "ok");
            return;
        }
        showNotice((reason || "Too many requests, slow down") + "!");
        checkLabel.textContent = "Wait " + secs + "s\u2026";
        secs--;
    };
    tick();
    retryTimer = setInterval(tick, 1000);
}

// -- Render ------------------------------------------------------
function el(tag, cls, text) {
    var e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
}
// hint gives node a dotted underline and text as its tooltip.
function hint(node, text) {
    node.classList.add("hint");
    node.title = text;
}
function row(key, valueNode, dim) {
    var r = el("div", "ip-row");
    r.appendChild(el("span", "ip-row-key text-label text-caps", key));
    var v = el("span", "ip-row-val" + (dim ? " text-dim" : ""));
    if (typeof valueNode === "string") v.textContent = valueNode; else v.appendChild(valueNode);
    r.appendChild(v);
    return r;
}
function portList(ports, used) {
    var frag = document.createDocumentFragment();
    ports.forEach(function (p, i) {
        frag.appendChild(el("span", p === used ? "port-used text-strong" : "port-struck", String(p)));
        if (i < ports.length - 1) frag.appendChild(document.createTextNode(" "));
    });
    return frag;
}

// One line per port tried, naming the port when there are several.
function statusLines(statuses) {
    var frag = document.createDocumentFragment();
    statuses.forEach(function (s, i) {
        if (i > 0) frag.appendChild(document.createElement("br"));
        frag.appendChild(document.createTextNode(statuses.length > 1 ? s.port + ": " + s.text : s.text));
    });
    return frag;
}

// Minecraft's 16 colours, by legacy code 0-9a-f.
var MC_COLORS = ["000000", "0000aa", "00aa00", "00aaaa", "aa0000", "aa00aa", "ffaa00", "aaaaaa",
    "555555", "5555ff", "55ff55", "55ffff", "ff5555", "ff55ff", "ffff55", "ffffff"];
// Bedrock's own colours: a brighter 9, and the material colours g-w, where
// m and n are colours, not strikethrough and underline.
var BEDROCK_COLORS = {
    "9": "447fff", g: "efce16", h: "d9ccb8", i: "a9b4b7", j: "8f727d", m: "ee222c", n: "c87363",
    p: "ffbf1e", q: "13a045", s: "5fecff", t: "577bff", u: "b66cdd", v: "ff6a00", w: "8bb3ff"
};
// Server colours darker than this lightness (0-255) are lifted to it, so
// they stay readable on the dark cards.
var MIN_LIGHTNESS = 120;

function readable(hex) {
    var c = [0, 2, 4].map(function (i) { return parseInt(hex.slice(i, i + 2), 16); });
    var l = 0.299 * c[0] + 0.587 * c[1] + 0.114 * c[2];
    if (l < MIN_LIGHTNESS) {
        var mix = (MIN_LIGHTNESS - l) / (255 - l);
        c = c.map(function (v) { return Math.round(v + (255 - v) * mix); });
    }
    return "rgb(" + c.join(",") + ")";
}

// Scrambled text (code k) shows random characters in place of its own and
// swaps them every 50 ms, as the game does every frame. The page font is
// monospaced, so the width stays. With reduced motion they stay put.
// Screen readers skip scrambled text.
var SCRAMBLE_CHARS = "!\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~";
var scrambleTimer = null;

function scrambled(text) {
    return Array.from(text, function (ch) {
        return /\s/.test(ch) ? ch : SCRAMBLE_CHARS.charAt(Math.floor(Math.random() * SCRAMBLE_CHARS.length));
    }).join("");
}
function scrambleAll() {
    var spans = document.querySelectorAll(".mc-k");
    if (!spans.length) { clearInterval(scrambleTimer); scrambleTimer = null; }
    spans.forEach(function (s) { s.textContent = scrambled(s.dataset.text); });
}

// mcText renders text with legacy colour codes, a section sign plus one
// character, as styled spans, as the game of the edition does. In Java a
// colour resets the formatting, and a hex colour is x followed by six codes
// of one digit each. Bedrock keeps bold and italic across colours and has
// more colours, no hex. Line breaks and runs of spaces show as sent.
function mcText(raw, bedrock) {
    var out = el("span", "mc-text");
    var style = {}, text = "";
    var flush = function () {
        if (!text) return;
        var s = el("span", "", text);
        if (style.color) s.style.color = readable(style.color);
        if (style.l) s.style.fontWeight = "600";
        if (style.o) s.style.fontStyle = "italic";
        var deco = [style.n ? "underline" : "", style.m ? "line-through" : ""].join(" ").trim();
        if (deco) s.style.textDecoration = deco;
        if (style.k) {
            s.className = "mc-k";
            s.dataset.text = text;
            s.textContent = scrambled(text);
            s.setAttribute("aria-hidden", "true");
            if (!scrambleTimer && !matchMedia("(prefers-reduced-motion: reduce)").matches) scrambleTimer = setInterval(scrambleAll, 50);
        }
        out.appendChild(s);
        text = "";
    };
    for (var i = 0; i < raw.length; i++) {
        var ch = raw.charAt(i);
        if (ch !== "\u00a7") { text += ch; continue; }
        var code = raw.charAt(++i).toLowerCase();
        if (!code) break;
        flush();
        var n = "0123456789abcdef".indexOf(code);
        var color = (bedrock && BEDROCK_COLORS[code]) || (n >= 0 ? MC_COLORS[n] : "");
        var hex = !bedrock && code === "x" && /^(\u00a7[0-9a-fA-F]){6}/.exec(raw.slice(i + 1));
        if (color) style = bedrock ? { color: color, l: style.l, o: style.o, k: style.k } : { color: color };
        else if (hex) { style = { color: hex[0].replace(/\u00a7/g, "").toLowerCase() }; i += 12; }
        else if (code === "r") style = {};
        else if ((bedrock ? "lok" : "lonmk").indexOf(code) >= 0) style[code] = true;
    }
    flush();
    return out;
}

var ICON_PREFIX = "data:image/png;base64,";

// headIcon paints the server icon, the PNG data URL the backend passes on,
// into a canvas. An image element would load the data URL, which a
// Content-Security-Policy without data: images blocks; decoding the bytes
// here loads nothing. Without createImageBitmap, or when the PNG does not
// decode, there is no icon.
function headIcon(info) {
    var icon = info && info.icon;
    if (!icon || icon.indexOf(ICON_PREFIX) !== 0 || typeof createImageBitmap !== "function") return null;
    var bytes;
    try {
        bytes = Uint8Array.from(atob(icon.slice(ICON_PREFIX.length)), function (c) { return c.charCodeAt(0); });
    } catch (e) {
        return null;
    }
    var canvas = el("canvas", "head-icon");
    canvas.width = 64; canvas.height = 64;
    createImageBitmap(new Blob([bytes], { type: "image/png" })).then(function (bmp) {
        canvas.getContext("2d").drawImage(bmp, 0, 0, 64, 64);
        bmp.close();
    }).catch(function () { canvas.remove(); });
    return canvas;
}

// players is "online / max"; a count the server did not provide shows as "?".
function players(info) {
    var n = [info.players_online, info.players_max];
    if (n[0] === undefined && n[1] === undefined) return "";
    return n.map(function (v) { return v === undefined ? "?" : v; }).join(" / ");
}

// Bedrock's transports, as the More section and the log name them. Java
// has one, so its cards show none.
var TRANSPORTS = { nethernet: "NetherNet (TCP)", raknet: "RakNet (UDP)" };
var NETHERNET_HINT = "The server's NetherNet signalling answered. The game traffic, WebRTC over UDP, is not tested.";
var BARE_HINT = "The server answered but provided no details. Vanilla Bedrock servers do so when LAN visibility is off (enable-lan-visibility=false).";

function announced(info) {
    return [info.port4 && "v4 " + info.port4, info.port6 && "v6 " + info.port6].filter(Boolean).join(", ");
}

var cardCounter = 0;
// moreOpen is whether a card's More section is open, by card, so that a new
// check shows it as the user left it.
var moreOpen = {};

function ipCard(r, label) {
    var state = r.state;
    var cls = state === "online" ? "online" : state === "offline" || state === "unreachable" ? "offline" : "unknown";
    var card = el("div", "card ip-card " + cls);
    var head = el("div", "ip-card-head text-strong");
    var title = el("span", "head-title");
    title.appendChild(el("span", "", label));
    var icon = state === "online" ? headIcon(r.info) : null;
    if (icon) title.appendChild(icon);
    head.appendChild(title);
    var badges = el("span", "badge-group");
    // The states the backend caches say whether this answer came from its cache.
    if (CACHED_STATES[state]) badges.appendChild(el("span", r.cached ? "badge cache" : "badge live", r.cached ? "Cached" : "Live"));
    if (r.srv) badges.appendChild(el("span", "badge srv", "SRV"));
    if (state === "online" && r.ports_tried.length > 1) badges.appendChild(el("span", "badge fallback", "Fallback"));
    var badgeText = {
        online: "Online", offline: "Offline", unreachable: "Unreachable", no_dns: "No DNS",
        dns_error: "No DNS", omitted: "Omitted", no_route: "Unavailable"
    }[state] || state;
    badges.appendChild(el("span", "badge " + cls, badgeText));
    head.appendChild(badges);
    card.appendChild(head);
    if (r.ip) card.appendChild(el("div", "ip-resolved text-small text-muted", r.ip));

    var rows = el("div", "ip-rows");
    card.appendChild(rows);

    if (r.srv) {
        var redirect = row("Redirect", r.srv.host + ":" + r.srv.port);
        hint(redirect.firstChild, "Redirected by the DNS SRV record " + r.srv_record + ". Game clients follow it too.");
        rows.appendChild(redirect);
    }

    if (state === "online") {
        var info = r.info || {};
        // A server may answer without telling anything about itself.
        var bare = Object.keys(info).every(function (k) { return k === "transport"; });
        rows.appendChild(row("Port", portList(r.ports_tried, r.port)));
        if (r.rtt_ms) rows.appendChild(row("Latency", r.rtt_ms + "ms" + (r.cached ? ", cached " + r.age_s + "s ago" : "")));
        if (bare) {
            var details = row("Details", "No info provided", true);
            hint(details.lastChild, BARE_HINT);
            rows.appendChild(details);
        } else {
            rows.appendChild(players(info) ? row("Players", players(info)) : row("Players", "not provided", true));
        }
        if (info.server_name) rows.appendChild(row("Server Name", mcText(info.server_name_raw || info.server_name, true)));
        if (info.motd) rows.appendChild(row("MOTD", mcText(info.motd_raw || info.motd, false)));
        if (info.version) rows.appendChild(row("Version", info.version));

        var extra = [
            ["Transport", TRANSPORTS[info.transport], info.transport === "nethernet" ? NETHERNET_HINT : ""],
            ["Level", info.level && mcText(info.level_raw || info.level, true)], ["Game Mode", info.game_mode],
            ["Protocol", info.protocol === "-1" ? "-1 (any)" : info.protocol], ["Edition", info.edition], ["Announced", announced(info)],
            ["Server ID", info.server_id], ["Online", info.player_sample && info.player_sample.join(", ")],
            ["Secure Chat", info.enforces_secure_chat === undefined ? "" : info.enforces_secure_chat ? "enforced" : "not enforced"],
            ["Contact", info.contact]
        ].filter(function (kv) { return kv[1]; });
        if (extra.length) {
            var id = "card-extra-" + (++cardCounter);
            var cb = el("input", "card-extra-toggle");
            cb.type = "checkbox"; cb.id = id; cb.setAttribute("aria-hidden", "true");
            cb.checked = !!moreOpen[label];
            cb.addEventListener("change", function () { moreOpen[label] = cb.checked; });
            rows.appendChild(cb);
            var extraWrap = el("div", "ip-rows-extra");
            extra.forEach(function (kv) {
                var line = row(kv[0], kv[1]);
                if (kv[2]) hint(line.firstChild, kv[2]);
                extraWrap.appendChild(line);
            });
            rows.appendChild(extraWrap);
            var toggle = el("label", "ip-row ip-row-toggle");
            toggle.htmlFor = id;
            var tl = el("span", "toggle-label text-small");
            tl.appendChild(el("span", "toggle-more", "\u25BC More"));
            tl.appendChild(el("span", "toggle-less", "\u25B2 Less"));
            toggle.appendChild(tl);
            rows.appendChild(toggle);
        }
    } else if (state === "offline" || state === "unreachable") {
        rows.appendChild(row("Status", statusLines(r.statuses), true));
        rows.appendChild(row("Ports tried", portList(r.ports_tried, -1)));
    } else {
        rows.appendChild(row("Info", r.reason || "", true));
    }
    return card;
}

function render(data) {
    queriedAt = data.queried_at;
    cacheExpiry = 0;
    [data.ipv4, data.ipv6].forEach(function (r) {
        if (r.cached) cacheExpiry = Math.max(cacheExpiry, queriedAt + CACHE_TTL - (r.age_s || 0));
    });
    updateTimeAgo();

    var grid = $("ip-grid");
    grid.textContent = "";
    grid.appendChild(ipCard(data.ipv4, "IPv4"));
    grid.appendChild(ipCard(data.ipv6, "IPv6"));

    var showDebug = [data.ipv4.state, data.ipv6.state].some(function (st) {
        return st === "offline" || st === "unreachable" || st === "no_route" || st === "dns_error";
    });
    var dbg = $("debug-log");
    dbg.textContent = "";
    data.log.forEach(function (line) {
        var cls = "";
        if (line.indexOf("ONLINE") === 0) cls = "d-ok";
        else if (/^(ERROR|OFFLINE|UNREACHABLE)/.test(line)) cls = "d-err";
        else if (line.indexOf("failed") >= 0 || line.indexOf("retrying") >= 0) cls = "d-warn";
        dbg.appendChild(el("div", cls, line));
    });
    $("debug-card").hidden = !showDebug;
    $("results").hidden = false;
}

// -- Startup, submit, deep links ---------------------------------
form.addEventListener("submit", function (e) {
    e.preventDefault();
    var q = readForm();
    if (!q.host) { hostEl.focus(); return; }
    validatePortField(port4El);
    validatePortField(port6El);
    if (!validPort(q.port4) || !validPort(q.port6)) return;
    history.pushState(null, "", "?" + toParams(q).toString());
    runCheck(q);
});

function loadFromURL() {
    var q = fromParams(new URLSearchParams(window.location.search));
    fillForm(q);
    if (q.host && validPort(q.port4) && validPort(q.port6)) runCheck(q);
}
window.addEventListener("popstate", loadFromURL);

loadFromURL();
// The footer shows the web host's last copy of the backend's health, as it
// is; the web host answers at once and refreshes an older copy afterwards.
if (backendReady) hostHealth().then(function (h) { if (h.known) showHealth(h); });
