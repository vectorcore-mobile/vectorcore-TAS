# ORIGIN — internal/b2bua

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/b2bua`
- Source commit: 8ab563fde56c0dfe62165673c754b063bfd422a7 (2026-12-19)
- Copied: 2026-12-23

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.

For an application server as a routeing B2BUA (TS 24.229 §5.7.5; the source serves an IBCF):

- `Side.RecordRoute`: our own Record-Route in the INVITE and in the responses that make a dialog;
  it is left out of the route sets we use. Without it a Contact cannot cross.
- `Config.KeepContact`: a Contact that crosses unchanged (`isfocus`, §5.7.5.1).
- Otherwise our Contact carries the parameters of the one received (feature tags).
- Both legs may be on one `Side`, and a call may pass more than once: `farSide` (was
  `otherSide`) looks a dialog up one way only and goes on to the far end. The source also accepts
  the tags the other way round, which with one side would translate an ID back again.
- `Engine.Translate`, `Has`, `Owns`, `Shutdown`; `WhyNoACK`.
- No target reached: 408 after a timeout, 503 after a transport error (RFC 3261 §8.1.3.1), not the
  504 that TS 24.229 §5.10.2.1 gives for an IBCF.

Fixes that also apply to vectorcore-IMS (to report there):

- CANCEL: the INVITE is marked cancelled before its call is looked up. The other way round, a
  CANCEL that comes while the INVITE is being routed was answered 200 and then lost.
- A cancelled INVITE or re-INVITE with no final response is given up after 64*T1 (RFC 3261 §9.1).
  Before, the call stayed for good.
- The CANCEL also goes when only a 100 has come (§9.1: any provisional response). Before, it
  waited for another one, and a call cancelled then could stay for good.
- `Release` before the answer: the call lasts until its INVITE is over, so a 200 that crosses the
  CANCEL is acknowledged and ended.
- A CSeq lower than the last one is refused only when the request also arrived later
  (`txn.Server.Arrival`, as `internal/ua` here).

## Known gaps

- OPEN: RFC 3261 §13.3.1.1, RFC 3262 — a 1xx to a re-INVITE is not relayed; a reliable one is
  acknowledged here, so an SDP answer in it would be lost. No capture shows one.
- A re-INVITE before the first INVITE is answered gets 491.
- Session timers (RFC 4028) only pass through: a call whose phones both vanish without a BYE stays
  until somebody ends it.
