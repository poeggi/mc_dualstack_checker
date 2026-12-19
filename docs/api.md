# API

The API is the backend. A live instance runs at `https://mcdscheck-api.poggensee.it`. Use it from your own code; it allows cross-origin requests from any site. Its root is a landing page. It links the web frontend (live checker), this document, the source and the usage statistics, and shows one example request. Its `robots.txt` asks all crawlers, AI crawlers included, to stay away.

NOTE: The live instance at poggensee.it is free to use for non-commercial users or purposes only.

The web frontend sends its probes to the API directly from the browser. It reads the API's health through its web host (see README).

All answers of `/ping` and `/health` are JSON with `Cache-Control: no-store`. With `format=text` added, any answer comes as `text/plain` instead, for text browsers that would otherwise offer a download. Errors are `{"error": "<message>"}` with a 4xx/5xx status. Cross-origin pages can read `Retry-After`. `/ping` and `/health` answer methods other than GET and HEAD with `405`. Other paths answer `404`. The live instance also serves its landing page at `/`.

## `GET /ping`

```
GET /ping?ip=<addr>&port=<n>&edition=bedrock|java[&host=<name>][&id=<id>]
GET /ping?host=<name>&family=4|6&port=<n>&edition=bedrock|java[&id=<id>]
```

One probe against one address and port. `edition` defaults to `bedrock`. `info.transport` names the transport that answered.

- Java: the Server List Ping over TCP (`tcp`). The legacy ping (`0xFE`) is not sent. A server that answers only that is `offline`.
- Bedrock: two transports, raced like Happy Eyeballs. The NetherNet status (`nethernet`) is `GET /v1/join` over TCP, plain HTTP first, then once over TLS when the plain request connected but got no 2xx. The RakNet unconnected ping (`raknet`) is UDP. NetherNet starts first. RakNet starts 250 ms later, or at once when NetherNet failed. NetherNet's status wins: a RakNet status waits for it at most 500 ms. So a RakNet-only server behind a firewall that silently drops TCP answers up to 750 ms later. Probes go straight to the server; no relay or Xbox service is involved.
- A NetherNet server listens on one TCP port for IPv4 and IPv6. A NetherNet answer shows that the server's signalling answers; the game traffic (WebRTC over UDP) is not tested.
- A server that answers without its status is `online` with `info` holding only `transport`: a NetherNet 2xx with an empty body, or a RakNet pong without its text. Vanilla servers answer this way when `enable-lan-visibility` is off. Such an answer waits at most 500 ms for a status from the other transport.

With `ip` (literal IPv4 or IPv6, brackets allowed), the address family follows `ip`. An IPv4-mapped IPv6 address (`::ffff:a.b.c.d`) answers `400`; give the IPv4 address instead. Without `ip`, the backend resolves `host` and probes its first public address in `family`: `4` for the A record, `6` for AAAA. The two families never fall back to each other.

`host` is also sent in the Java handshake and as the host of the NetherNet request, since proxies route on it. Without `ip` it is the system name for the limits; with `ip`, see Limits.

Java names at port 25565 follow the SRV record `_minecraft._tcp.<host>`, as Java clients do. The backend then looks up and probes the record's target and port, and sends the target in the handshake. Clients send the target at login. Their status ping sends it from Java 26.4 on; older clients send the typed name there. The answer carries `srv`, also for `no_dns` and `dns_error`. Without a usable record, or when the SRV lookup fails or takes longer than 2 s, the name is used as given. Other ports, literal addresses and Bedrock never look up SRV.

`id` is a Java connection ID. Java servers from 26.4 on can answer only clients that send one of their `allowed-connection-ids`. Players type it as `<id>@<host>`. The handshake then carries `<host>?_id=<id>`, encoded as the client does it. Name lookups and SRV use the name without the ID. The ID has 1 to 64 printable ASCII characters, no comma and no space at either end: servers split their list at commas and trim the entries. Other IDs, and `id` with another edition, answer `400`. Servers read the handshake host up to 1024 characters from 26.4 on, older ones up to 255. A longer `<host>?_id=<id>` is refused like a wrong ID. The game hits the same limit.

`host` must be a DNS name of letters, digits, hyphens and underscores, labels of at most 63 characters, 253 in total; a trailing dot is allowed. Otherwise the request answers `400`, or with `ip` the name is ignored.

Internal addresses in `ip` answer `400`: loopback, unspecified, link-local, RFC 1918, shared (`100.64.0.0/10`), unique local (`fc00::/7`), site-local, multicast, documentation, benchmarking, 6to4, Teredo, segment routing, IPv4-compatible and reserved ranges, and the checker host's own addresses. NAT64 forms of those count as well.

Name lookups reveal nothing internal. These answer `no_dns`, exactly like a name without a record:

- Names that are never looked up: single labels, `localhost`, and names under `.localhost`, `.local`, `.internal`, `.lan`, `.home`, `.corp`, `.localdomain`, `.intranet`, `.private`, `.arpa`, `.test`, `.example`, `.invalid` or the checker host's own DNS search domains.
- Names whose records in `family` are all internal addresses.

Names are looked up as absolute names, so the checker host's search domains are never appended.

```json
{
  "state": "online",
  "ip": "2001:db8::1",
  "rtt_ms": 23,
  "cached": true,
  "age_s": 41,
  "info": {
    "transport": "raknet",
    "edition": "MCPE",
    "server_name": "My Bedrock Server",
    "version": "1.21.50",
    "protocol": "766",
    "players_online": 3,
    "players_max": 20,
    "game_mode": "Survival",
    "level": "Bedrock level",
    "server_id": "1234567890123456789",
    "server_name_raw": "\u00a7bMy Bedrock Server",
    "port4": 19132,
    "port6": 19133
  }
}
```

| Field | Meaning |
|---|---|
| `state` | `online`, `offline`, `unreachable`, `no_route`, `no_dns` or `dns_error`, see below |
| `ip` | the probed address |
| `rtt_ms` | round trip, `online` only. Java: from Ping to Pong, as the client measures it; the whole exchange when the server does not answer the Ping within 1 s. NetherNet: from the request to the first byte of the answer. RakNet: the whole exchange |
| `error` | short reason, all states but `online` and `no_dns`, see below |
| `errors` | when no transport answered: the `error` of each transport tried, by transport name |
| `cached`, `age_s` | `cached` is present when answered from the 60 s cache; `age_s` is the result's age in seconds, 0 for a fresh probe |
| `srv` | `host` and `port` the name's SRV record sent the probe to, see above |
| `info` | server data; `server_name`, `level` and `game_mode` are Bedrock only, `edition`, `server_id`, `port4` and `port6` RakNet only, `motd`, `icon`, `contact`, `player_sample` and `enforces_secure_chat` Java only; formatting codes are stripped from `motd`, `server_name`, `level` and `version` |

More `info` fields:

- `transport`: how the server answered: `nethernet` (Bedrock, TCP), `raknet` (Bedrock, UDP) or `tcp` (Java). Mojang calls these transports.
- Names follow Mojang: a Java server has a `motd`, a Bedrock server a `server_name` (`server-name`), a `level` (`level-name`) and a `game_mode`.
- NetherNet sends `game_mode` as a number: it becomes `Survival`, `Creative` or `Adventure`; other numbers stay as sent.
- Text from a server is passed on as valid UTF-8, without control characters other than the line break, without format characters such as bidi overrides, and cut to a length: 256 bytes for `motd`, `server_name` and `contact`, 2048 for the raw forms, 64 for the other fields.
- `motd_raw`, `server_name_raw`, `level_raw`: the text with its formatting codes, a section sign plus one character. Left out when there are none. Java colours become such codes too; a hex colour is `x` followed by six codes of one digit each.
- `icon`: the Java server icon as a `data:image/png;base64,` URL. Only 64x64 PNGs of at most 16 KiB are passed on.
- `contact`: how to reach the operators, as a Java server sends it (`status-contact-details`, Java 26.4 on).
- `player_sample`: the names a Java server lists as online, at most 12, formatting codes stripped. Left out when it lists none; servers with `hide-online-players` send none, and some send text lines instead of names.
- `enforces_secure_chat`: whether a Java server enforces signed chat (`enforce-secure-profile`). Left out when the server does not say.
- `players_online`, `players_max`: left out when the server sends no counts.
- `motd`: a Java description may be a string, a text component or an array of them. A `translate` component shows its `fallback`. Components without text, such as `object`, show nothing. Fields of an unexpected type are left out.
- `protocol`: for Java, `-1` when the server accepts several game versions. The probe asks with protocol -1, and such servers, proxies mostly, answer with the number they are asked with.
- `port4`, `port6`: the ports a Bedrock server announces. They are its own settings, meant for LAN discovery. Behind port forwarding they differ from the probed port.

States:

- `online`: the server answered.
- `offline`: no valid answer. The server was silent, refused the port, or sent data that is not a Minecraft status.
- `unreachable`: something other than the server rejected the probe: a router or firewall on the way answered with ICMP unreachable or administratively prohibited.
- `no_route`: the checker host itself has no connectivity for this address family.
- `no_dns`: `host` has no record in `family`. Name lookups only.
- `dns_error`: resolving `host` failed. Name lookups only.

`error` per state:

- `offline`: `no response (timeout)`, `refused (port closed)`, `refused (reset)`, `refused (closed)`, `invalid data (<detail>)` such as `invalid data (bad raknet magic)`, or `failed (unknown error)`. For Bedrock, `error` is RakNet's; `errors` has NetherNet's too, such as `invalid data (HTTP 404)`, `invalid data (not a NetherNet status)` or `invalid data (no HTTP answer)`. For Java also `connected, no status (status disabled or connection ID required)`, and `connected, no status (status disabled or wrong connection ID)` when `id` was given: the server accepted the connection and closed it without a status. Vanilla servers do that when their status is off or the ID does not match.
- `unreachable`: `rejected (no route to host)`, `rejected (host unknown)`, `rejected (prohibited)` or `rejected (network unreachable)`.
- `no_route`: `network unreachable`, `no source address` or `family not supported`.
- `dns_error`: `timeout` or `error`.

## Changes in 2.0.2

- New `info` fields for Java: `player_sample` and `enforces_secure_chat`.

## Changes in 2.0

- Bedrock servers are probed over NetherNet and RakNet. `info.transport` says which answered; failed probes list each transport's error in `errors`.
- A server that answers without details is `online` with `info` holding only `transport`.
- Renamed to Mojang's words: `map` is `level`, `map_raw` is `level_raw`, `gamemode` is `game_mode`. Bedrock answers carry `server_name` and `server_name_raw`; `motd` and `motd_raw` are Java only.
- `players_online` and `players_max` are left out when the server sends no counts.
- New: `id` (Java connection IDs), `info.contact`, `errors`.
- Java `rtt_ms` is the time from Ping to Pong, as the client measures it; it was the whole exchange.
- Results are cached per name and connection ID too.

## `GET /health`

`{"ok": true, "version": "v1.1.0", "ipv6": true}`.

The backend refreshes this status every 7 seconds. A request returns the last result. `ipv6` reports whether the host has a global IPv6 address; the page warns when it is false.

## Usage statistics

`/stats` is a page with charts. The numbers behind it are in `/stats/minutes.json`, `/stats/hours.json`, `/stats/days.json` and `/stats/months.json`. The backend writes each file when a period of its kind ends and serves it from disk. Clients may cache them for 60 seconds.

Counted are `/ping` requests that pass the limits, and unique clients. A client is an IPv4 address or the /64 of an IPv6 address. Unique clients are HyperLogLog estimates, within about 2 %; no addresses are stored. Only finished periods are listed: the last 60 minutes, 48 hours, 30 days and 12 months, in UTC, newest first.

Both numbers are split two ways, and each split adds up to the total. `ipv4` and `ipv6` split by the client's address family. `cached` and `fresh` split by cache use. A request is `cached` when its answer is the cached result, the one marked `cached: true`. All other requests are `fresh`. A client is `cached` when it got no fresh answer in that period. Periods counted before this split existed have no `cached` and `fresh`.

`servers` counts the distinct server addresses and ports probed, cached answers included, split by the family of the server's address: a server checked over both families counts once in each. These are HyperLogLog estimates too; no addresses are stored. Periods counted before servers were counted have no `servers`.

```json
{
  "updated": "2026-09-25T12:00:01Z",
  "periods": [
    {"start": "2026-09-25T11:59:00Z", "ipv4": {"requests": 7, "clients": 3}, "ipv6": {"requests": 4, "clients": 2},
     "fresh": {"requests": 6, "clients": 3}, "cached": {"requests": 5, "clients": 2},
     "servers": {"ipv4": 4, "ipv6": 2}},
    {"start": "2026-09-25T11:58:00Z", "ipv4": {"requests": 12, "clients": 5}, "ipv6": {"requests": 0, "clients": 0},
     "fresh": {"requests": 12, "clients": 5}, "cached": {"requests": 0, "clients": 0},
     "servers": {"ipv4": 3, "ipv6": 0}}
  ]
}
```

## Caching

Probe results are cached for 60 seconds per `edition`, address, `port`, `host` and `id`, online and offline alike. Proxies answer per name, and servers with connection IDs answer only the right ID, so a result is never shared across names or IDs. Concurrent identical probes are coalesced into one. Cached answers carry `cached: true`; `age_s` is always present, 0 for a fresh probe.

Name lookups are cached for 60 seconds per name and family, SRV records per name. Missing records are cached too; failed lookups and timeouts are not.

## Limits

Per client address: an IPv4 address, or the /64 of an IPv6 address. Callers are charged for their own address, so visitors of the web frontend for theirs.

- **Distinct systems.** At most 8 different systems within a sliding 60 second window. A system is the `host` given, or the literal address. With both `ip` and `host`, it is the `host` only when a lookup within the last 2 minutes found the name at that address; otherwise it is the address. Both families and all port fallbacks of one check count once. A system stays in the window for 60 seconds after its latest check. A 9th system blocks the client until the oldest one leaves the window, but at least 7 seconds.
- **New checks per server address.** A probe that no cached answer covers is a new check. At most 6 new checks of one address within 60 seconds, whatever `port`, `host` or `id`. Over it: `429` with `Retry-After` for this request only; cached answers still come.
- **Health.** More than 4 `/health` requests within 7 seconds start a 60 second cooldown.
- **Request budget.** 16 requests; 4 come back together every 7 seconds. Over it: `429` with `Retry-After` naming the seconds until the next 4 arrive.

While a client is blocked, every valid request answers `429` with `Retry-After`. The JSON `error` names the limit.

Per server address, across all clients: at most 10 clients start new checks of one address within 60 seconds. An 11th gets `429` with `Retry-After` for its new checks; cached answers still come. Together with the limit above, no address gets more than 60 new checks a minute, however many clients ask.

Global: at most 128 probes and name lookups in flight. Above that the backend answers `503` with `Retry-After: 5` instead of queueing. The same `503` comes when 65536 server addresses are already being tracked.

At most 65536 clients are kept. A new client then replaces the longest idle of 64 clients picked at random that are not blocked. Only when none of them is free do new clients share one set of limits. At most 10000 cached results are kept; beyond that, probes run uncached.

## Running your own

The backend listens on `127.0.0.1` only; put a reverse proxy in front of it. It serves the API host's pages too, and sets its own response headers. It reads `PORT` (default `8080`), `ALLOWED_ORIGINS` (comma-separated, `*` for any), `STATE_DIRECTORY` (where the usage numbers go; the image sets `/state`) and `FILTER_INTERNAL_TARGETS`. The last one defaults to `true`; `false` allows probes to internal addresses and internal answers of name lookups, for tests against local servers. Local names such as `.lan` are still never looked up; use the server's IP address.
