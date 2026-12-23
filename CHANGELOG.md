# Changelog

## 0.8.0-3 - 2026-12-22

- Changes to the app; still upstream 0.8.0.
- Update the bundled tailscale.com library to 1.106.7.
- **Security:** another website could change the app's settings through the
  browser of somebody who was logged in to the camera. Changes now need the
  header `X-Tailcat-Action`, which other websites can't send. Scripts that change
  settings through `api/` must send it too, with any value.
  The camera's own API can still be misused this way, which Axis
  [can't change](https://www.axis.com/files/faq/Advisory_Cross-Site_Request_Forgery.pdf):
  don't open other websites while logged in as an administrator.
- New **Hybrid post-quantum mode** setting, off by default (experimental
  upstream). Clients need tailcat 0.8.0 or later: version 0.7.0 and older can't
  connect to a camera that has it on. Turning it on or off changes the address.
- New look for the app's page, like Event Engine and the camera's own pages: a
  menu on the left (Connection, Settings), the state of the tunnel always at the
  top, light and dark, and a layout for phones. All settings and functions are
  the same.
- The page tells when there is a newer version, with a link to it, and has a
  *Check for updates* button. The browser asks GitHub at most once a day.
- The menu can be reduced to its icons, with the button at the left of the header.
- After an update, the browser fetches the page's new style and script files by itself.
  Before, it could go on using the old ones, and the page looked wrong until a forced refresh.

## 0.8.0-2 - 2026-12-16

- Changes to the app; still upstream 0.8.0.
- Forwarded TCP ports also accepts mappings: `8080:80` serves the device's port
  80 as port 8080, and `5555:10.2.200.213:5555` reaches a host on the local
  network. Mapping to a host exposes it to every allowed client. Plain ports
  and saved settings work as before. An invalid entry is now refused with the
  reason shown; before, the settings page dropped it silently.
- New Access log setting, off by default. It logs each client allowed or
  refused and each connection, with the client's key and whether the path is
  direct or relayed.
- Security: update `golang.org/x/net` to 0.64.0 (GO-2026-7051, IDNA CPU
  exhaustion) and build with Go 1.27.5 (GO-2026-7052). `golang.org/x/crypto`
  stays at 0.59.0 through a module replacement: 0.60.0 panics in
  `nacl/box.Precompute` on a low-order key, which tailscale.com uses for peer
  disco keys. A Renovate rule now holds it below 0.60.0, so the replacement
  is not bumped again.
- Declared minimum AXIS OS (`compatibleOsVersions`) lowered from 12.10.68 to 11.11, the oldest AXIS OS the app is device-tested on. AXIS OS before 12.10 ignores the field; on 10.x the settings page cannot reach the app (reverse proxies need 11.8 or later).

## 0.8.0-1 - 2026-11-30

- Changes to the app; still upstream 0.8.0.
- An allowed client entry that is not a node key (`nodekey:` and 64 hex digits)
  is refused when saving, with the reason shown. Before, it was saved and the
  tunnel then failed to start, silently at boot with Start automatically on.
  Lists saved by older versions still load as they are.
- The package now ships `THIRD_PARTY_LICENSES.txt` with the license of every
  Go module compiled into the binary (tailscale.com and its dependencies),
  generated at build time.

## 0.8.0 - 2026-11-23

- Update to upstream 0.8.0.

## 0.7.1 - 2026-11-13

- Update to upstream 0.7.0.
- Fix HTTPS through the tunnel on AXIS OS 13. Its web server answers
  `127.0.0.1` in plain HTTP on every port, 443 included, so HTTPS to the
  camera through the tunnel failed. Forwarded ports now connect to `[::1]`,
  which every AXIS OS version serves like the network (with TLS on 443), and
  fall back to `127.0.0.1` for services that listen only there (such as port
  80 on an HTTPS-only device).
- Security: build with Go 1.27.3, which distrusts the compromised eMudhra TLS
  intermediate certificates
  ([TS-2026-013](https://tailscale.com/security-bulletins#ts-2026-013)).
  Tailcat fetches the DERP map and connects to DERP relays over TLS, so a
  certificate from those intermediates could redirect or disrupt relaying.
  Forwarded traffic stays WireGuard-encrypted end to end.
- The Go builder image is now pinned to a patch release (`1.27.3`) instead of
  the floating `1.27` tag, so a cached older image cannot be reused.
- Update tailscale.com to 1.104.6.

## 0.7.0 - 2026-09-20

- Update to upstream 0.7.0.

## 0.6.0

- Initial pre-release, tracking upstream tailcat v0.6.0.
- Verified on an AXIS P3288-LV (ARTPEC-9, aarch64, AXIS OS 12.11). The armv7hf
  package builds and is confirmed 32-bit ARM but has not been run on a device.
- Forwards selected TCP ports (default 80, 443, 554, 22) over Tailscale's data
  plane with no account, no control plane, and no inbound ports.
- Forwards to the device's own services, so connections are authenticated by
  the device's existing credentials and the app needs no root privilege.
- Ephemeral key by default; optional pinned address persisted 0600 in
  localdata and never placed in the device parameter store.
- Optional exit node, off by default, with a restricted mode limited to listed
  subnets.
- Optional client key allow-list.
- Optional auto-stop after inactivity or after a fixed time.
- Web UI shows the address, and lists connected clients with active and total
  connection counts so a leaked address is visible.
- The tailcat address is never written to the system log.
