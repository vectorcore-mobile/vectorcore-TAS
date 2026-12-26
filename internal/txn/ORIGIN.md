# ORIGIN — internal/txn

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/txn`
- Source commit: 93861bf6252729a2420cafa84a268cae260dbdda (2026-12-09)
- Copied: 2026-12-09

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
- `Server.Arrival`: numbers requests in the order they arrived (2026-12-22, for `internal/ua`).
- `Config.AtOnce`: an INVITE that is answered at once gets no 100 first (2026-12-26, for modules that are off).
