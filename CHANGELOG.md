# Changelog (Hei-XiaoHu fork)

## v1.13-hx.10

- Avoid a false rollback when systemd reports a `Type=simple` node running
  before it has executed the new binary. The updater still verifies the PID,
  executable and service health after startup.

## v1.13-hx.9

- Add opt-in `xbctl auto-update` for stable releases from Hei-XiaoHu/Xboard-Node.
  The systemd timer checks versions and SHA-256 digests, supports custom paths
  and multiple services, preserves stopped services and rolls back on failed
  restart or health checks.

## v1.13-hx.8

- Xray-core v26.11.9: backport panic fixes for duplicate XHTTP GET requests,
  oversized Shadowsocks UDP packets and Hysteria fragment counts above 255.
- Update sing-box to v1.14.10 and sing-quic to its matching revision. This fixes
  external UI ZIP path traversal and connection leaks. Check custom route and DNS
  rule actions before upgrading: unknown fields are now rejected.
- Update `golang.org/x/net` to v0.64.0 (GO-2026-7051 and GO-2026-7052).

## v1.13-hx.6

- Xray-core v26.11.9 (uTLS/ALPS, VLESS Multiplex, XHTTP/XDRIVE transport work) plus two
  upstream fixes that are not released yet: HTTPUpgrade no longer loses data, and a TLS Client
  Hello split by a small MTU is sniffed instead of being treated as garbage.
- sing-box v1.14.8 plus two upstream security fixes that are not released yet:
  - TLS client authentication bypass in the HTTP/Trojan/TUIC inbounds and a certificate
    hot-reload race (inbound TLS).
  - UDP/QUIC sniffing could exhaust memory on crafted traffic.
- sing-quic follows sing-box v1.14.8; REALITY follows xray-core v26.11.9.
- Security: `github.com/gorilla/websocket` v1.5.4-0.20240701034025 (GO-2026-6278, weak PRNG for
  the WebSocket mask key) and `go.opentelemetry.io/otel` v1.47.0 (GO-2026-6974). The release also
  picks up the Go 1.27.4 standard library fixes (net/http, crypto/tls, crypto/x509, html/template)
  that v1.13-hx.5's go1.27.0 build still carried.

## v1.13-hx.5

- Xray-core v26.10.31 plus two upstream fixes that are not released yet:
  - XTLS Vision with Mux/XUDP: concurrent mux sessions no longer corrupt the downlink. On
    VLESS + `xtls-rprx-vision` nodes, a client that opened several UDP sessions at once lost
    all of them on that connection ([XTLS/Xray-core#7336](https://github.com/XTLS/Xray-core/issues/7336)).
  - VLESS/Hysteria inbounds relayed through a VMess/Trojan/Shadowsocks custom outbound no longer
    end the request when the client sends nothing for 100 ms, which broke SSH, SMTP, MySQL and
    other protocols where the server speaks first ([XTLS/Xray-core#7318](https://github.com/XTLS/Xray-core/issues/7318)).
- Security: `github.com/andybalholm/brotli` v1.2.7 (GO-2026-6888, memory exhaustion on crafted
  streams) and `github.com/klauspost/compress` v1.20.2 (GO-2026-6865, panic on crafted frames).

## v1.13-hx.4

Security: MPTCP is now off on all listeners (both kernels and the health endpoint).
Go ≥ 1.24 opens MPTCP listeners by default, which is the demonstrated remote-root path of
Linux kernel CVE-2026-98432. The binary is built with `godebug multipathtcp=0`; an inbound that
explicitly asks for MPTCP (Xray `sockopt.tcpMptcp`, sing-box `tcp_multi_path`) still gets it.
This only removes the MPTCP attack path — **upgrade the server kernel** as well.

- Xray-core v26.10.31 (includes "DefaultListener: Disable MPTCP by default", DNS outbound buffer
  bound fix, QUIC sniffer hardening).

## v1.13-hx.3

All new options are off by default; without them the node behaves exactly like v1.13-hx.2.

### New: Reality runtime dest override + xver (xray only)

Kernel options, top-level or per instance (instance wins, unset inherits top-level, same as
`custom_config`; also accepted in `nodes[].kernel`):

| Option | Default | Effect |
|---|---|---|
| `xray_reality_dest_override` | `""` (use panel dest) | Replaces Reality `dest` in the runtime Xray config only, e.g. `127.0.0.1:8443`. The panel's `server_name` is still written to `serverNames`, so subscriptions do not change. |
| `xray_reality_xver` | `0` (off) | `1` or `2`: Reality sends a PROXY protocol v1/v2 header when it falls back to `dest`, so the local web server sees the visitor's real IP. |

Only applied to xray inbounds with `security: reality`. sing-box ignores them and logs a warning.

### New: `health_listen`

`health_listen: "127.0.0.1:65530"` (host:port, `[::1]:65530` works) binds the health endpoint to a
specific address. It takes precedence over `health_port`; unset keeps the old `:<health_port>`
(all interfaces). Same scope as `health_port`. `xbctl health`, `xbctl config health-port` and
`install.sh` follow it; `xbctl config health-url` prints the local probe URL.

### New: `xray_accept_proxy_protocol` (xray only)

`kernel.xray_accept_proxy_protocol: true` (top-level / instance / `nodes[].kernel`) adds
`streamSettings.sockopt.acceptProxyProtocol: true` to the inbound (merged with existing sockopt),
so a node behind a relay (e.g. realm with `send_proxy`) sees users' real IPs. It is ORed with the
panel's `accept_proxy_protocol`. UDP inbounds (hysteria, mKCP) are skipped with a warning; sing-box
ignores it with a warning.

**Connections without a PROXY header fail once this is on** — only enable it on nodes that are
reached exclusively through the relay.

### Example

```yaml
instances:
  - panel: { url: https://panel.example.com, token: TOKEN, node_id: 32 }
    kernel:
      type: xray
      xray_reality_dest_override: "127.0.0.1:8443"
      xray_reality_xver: 1
      # xray_accept_proxy_protocol: true   # only for landing nodes behind a relay
    health_listen: "127.0.0.1:65530"
```
