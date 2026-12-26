# ORIGIN — internal/proxy

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/proxy`
- Source commit: 93861bf6252729a2420cafa84a268cae260dbdda (2026-12-09)
- Copied: 2026-12-10

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
- The replay test's captures were copied to `testdata/pcaps/` with it.
- 2026-12-11 (M2.1, call forwarding): `Decision.Control` and `Control`: `Respond`, a
  provisional response made here (the 181 of TS 24.604 §4.5.2.6.4), and `GiveUp`, a
  CANCEL with a Reason for the hop being tried and then `Recover` (CFNR,
  TS 24.604 §4.5.2.6.3 item 2). A hop given up so is kept in `stale`; `failed`,
  `response`, `handle` and `drain` treat a stale hop as late. `cancelClient` takes a Reason.
  Tests: `TestControl`.
- 2026-12-11, **bug, also in vectorcore-IMS:** `late` deleted a hop given up by `Hop.Wait`
  from `stale` when its first provisional came, so a 2xx after the CANCEL was dropped
  instead of going to `Abandoned` (as `Hop.Wait`'s comment promises). Now the hop is kept,
  with `staleCancel` so that only one CANCEL is sent. Reported 2026-12-11 (vectorcore-IMS
  `temp/tas-proxy-late-2xx-handoff.md`).
- 2026-12-11, **from vectorcore-IMS 5b3975d:** the Reason header fields of a caller's
  CANCEL are copied into the CANCEL sent on (RFC 3326 §2): `cancelled(reasons)`,
  `callerReason`, `reasons`. Test in `TestCancel`.
- 2026-12-11, **from vectorcore-IMS de6530b:** the test rig's `find` locks `sent` (a data
  race with retransmission timers).
- 2026-12-24 (M5, announcements): `Decision.Defer`: the role may hold a failure of an INVITE back
  (`deferral`, `deferred`, `pass`; `finish` is split into `finish` and `answer`). Tests: `TestDefer`.
