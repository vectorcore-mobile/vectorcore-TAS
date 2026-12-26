# ORIGIN — internal/diameter

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/diameter`
  (`peer.go`, `pool.go`, `transport.go`, `codec/`, with their tests)
- Source commit: a2584969384f9138806fdd7d2a9d146b3c40fee2 (2026-12-11), the last change to the
  package; vectorcore-IMS HEAD was 4713e70
- Copied: 2026-12-22, for Sh (docs/plans/m2-sh.md) and later Ro

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
- New dependency `github.com/ishidawataru/sctp` (the version vectorcore-IMS uses): SCTP is a
  Diameter transport (RFC 6733 §2.1) and our DRA's peers use it.
- 2026-12-23: `Config.BaseAppIDs`, applications of no vendor, offered in a plain
  Auth-Application-Id (RFC 6733 §5.3.1), for credit control (Ro).
- 2026-12-23: `apps.go`, `ByApplication`: one peer, several applications (Sh and Ro).
- 2026-12-24: `result.go`, written for vectorcore-BSF, copied back from there for Zn.

## History in vectorcore-IMS (copied as it was there)

- Source: vectorcore-smsc, `internal/diameter` (`peer.go`, `transport.go`, `codec/`)
- Commit: 55bb8b139ed800db7e1ee115db943b018c1c17dc

### Local changes in vectorcore-IMS

`peer.go` was rewritten from the SMSC design. `codec/` was edited.

| Problem in the source | Change |
|---|---|
| Queue outlived the connection; old messages could be sent before CER | Queues belong to one connection |
| End-to-End Identifier repeated after 256 requests | 32-bit counter (RFC 6733 §3) |
| Application code ran on the read loop | Separate handler; full queue answers DIAMETER_TOO_BUSY |
| Reconnect delay grew and never reset | Fixed Tc interval (RFC 6733 §2.1, §12) |
| Messages up to 16 MB accepted | Configured limit, checked before the body is read |
| Timers and product name fixed in code | Required configuration |
| SCTP sent PPID 0 | PPID 46 (RFC 6733 §2.1, §11.5) |
| Timed-out SCTP dial could leak a connection | Late connection is closed |
| Watchdog did not follow RFC 3539 | RFC 3539 §3.4.1 [1]-[4] |
| Any peer name or application accepted | Checked (RFC 6733 §5.3) |
| Answers lacked Session-Id and Proxy-Info | Copied (RFC 6733 §6.2) |
| Error (E) bit could be copied to answers | Only P is copied |

Added locally: `pool.go` (several peers, backup or round robin, failover; `Up` tells whether any peer is open) and the REOPEN state.

2026-12-05: a REOPEN peer is no longer used as a last resort when no peer is open;
RFC 3539 §3.4.1 [5] keeps it out of service until three watchdogs are answered (operator decision).
The watchdogLoop comment that gave this as the reason for handling messages received
in REOPEN was corrected; whether to throw them away instead is left OPEN.

2026-12-11: `Peer.request` takes the SUSPECT signal before sending, not after; a peer that
turned SUSPECT in between left the request waiting for its timeout instead of failing over
(seen in CI as TestPoolFailsOverOnSuspect timing out).

SMSC-only applications, commands and SMS code were not copied.
