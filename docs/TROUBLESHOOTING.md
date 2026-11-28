# Troubleshooting

Run `docker compose logs --tail=100 bridge` and
`docker compose exec bridge bridge status --config /etc/bridge/config.yaml` first.
Run doctor with the service stopped so bind checks measure availability:

```sh
docker compose stop
docker compose run --rm bridge doctor --config /etc/bridge/config.yaml
```

| Symptom | Check/action |
| --- | --- |
| Configuration rejected | Unknown YAML keys, non-classic mode, invalid UUID, wrong interface or unassigned IPv4 are errors. Use the example fields exactly. |
| Avahi not ready | Check UDP 5353 and existing host avahi-daemon/mDNS responders. The private responder refuses conflicting stacks. Choose how to run one responder on the deployment host; the bridge does not alter host services. |
| AirPlay destination absent | Inspect Shairport/Avahi logs, selected interface, firewall and multicast forwarding. VPN interfaces, guest Wi-Fi and client isolation commonly separate source and receiver. Real sender discovery is required evidence. |
| Sonos unavailable | Discover on the selected interface, verify stable UUID and optional bootstrap IP. SSDP loss does not unregister AirPlay. Topology/service descriptions must be reachable. |
| Group playback refused | Enable existing-group support only if playing through the entire current group is intended. The service never ungroups automatically. |
| HTTP connection absent | Sonos must reach the configured LAN IPv4/port. Host networking does not make Docker Desktop interfaces equivalent to native Linux. No localhost/container-only address should be advertised. |
| Stream plays then stops | Inspect last_error, queue high water, HTTP unread bytes and encoder errors. A late FLAC reconnect may require a reset. Sustained drift needs a hardware occupancy trace, not larger buffers forever. |
| Ownership lost | Another source or unexplained renderer Stop/Pause ends automatic control. Start a fresh AirPlay session. |
| Receiver child exit | Container exits and Compose restarts it. Check conflict/configuration messages; do not hide failures with silence or assume Docker unhealthy status itself restarts anything. |
| Identity mismatch | Restore the previous receiver name. Deliberate renaming requires stopping and removing only the persisted identity file, causing a new identity. Never erase the whole volume casually. |

Default ports: mDNS UDP 5353 multicast, outbound SSDP UDP to 239.255.255.250:1900
with replies to an ephemeral selected-interface port, AirPlay TCP 5000 and UDP
6001 through 6010, HTTP audio TCP 8090 on the configured LAN address, management
TCP 8091 on loopback. Sonos HTTP/SOAP typically uses TCP 1400, but service URLs
come from device descriptions. No event callback listener is used. Classic mode
does not bind PTP UDP 319/320. No host D-Bus, Docker socket, sound device, host PID,
host IPC or privileged mode is required by the tested container setup.

`/live` means the process responds. `/ready` means listeners and required startup
completed. `/status` reports target availability separately. Idle with no sender
is normal. `doctor` prints individual failures and explicit unverified hardware
checks; its JSON report is diagnostic, not a certificate of audible playback.
