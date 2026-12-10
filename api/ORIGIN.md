# ORIGIN — api

Partly copied. Only the files named here come from the source; `tas.go` and `tas_test.go`
are written here (modelled on the source's `icscf.go`).

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `api`
- Source commit: 93861bf6252729a2420cafa84a268cae260dbdda (2026-12-09)
- Copied: 2026-12-10

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Copied files

- `settings.go` — whole.
- `common.go` — `Health`, `SIPCounters`, `LogLine`, `LogField` and `logLines` from the
  source's `pcscf.go`; the package comment from the same file.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
