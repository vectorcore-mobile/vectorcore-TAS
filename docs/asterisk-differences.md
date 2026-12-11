# Differences from the Asterisk TAS

Places where we deliberately behave differently from the Asterisk TAS this server replaces,
so that they are not "fixed" back.

| Behaviour | Asterisk | Ours | Source |
|---|---|---|---|
| Who forwarded a call | not checked (no capture of a forwarded call yet) | History-Info entries with `cause=` (RFC 7044, RFC 4458); never Diversion. Converting to Diversion for a carrier is the media gateway's job | TS 24.604 §4.5.2.6.2; operator decision 2026-12-11 (`docs/plans/m2.md` §6) |
| No-reply timer | fixed 20 s (vectorcore-xcap-Asterisk) | 20 s by default (`mmtel.cdiv.no_reply_timer`), or the user's own NoReplyTimer (5 to 180 s); started at the first 180, not when the call is offered | TS 24.604 §4.5.2.6.3 item 2, §4.8.1; GSMA IR.92 §2.3.8 |
