# ORIGIN — internal/sip

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/sip`
- Source commit: 93861bf6252729a2420cafa84a268cae260dbdda (2026-12-09)
- Copied: 2026-12-09

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
- `Reason(code)` added (2026-12-22): the reason phrase for a status reported in a REFER's NOTIFY.
- `digestanswer.go` and the reason phrases of 199 and 440 (2026-12-23, from vectorcore-IMS 92d2a63
  and later, for `internal/b2bua`).
- `key.go`, `UserKey` (2026-12-24): one form for all ways to write a user identity; was `Key` in `roles/tas/store`.
- The reason phrase of 469 (2026-12-25, RFC 6086, for the USSD module).
