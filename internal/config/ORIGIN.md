# ORIGIN — internal/config

- Source repo: vectorcore-IMS (github.com/vectorcore-mobile/vectorcore-IMS), `internal/config`
- Source commit: 93861bf6252729a2420cafa84a268cae260dbdda (2026-12-09)
- Copied: 2026-12-09

Fixes made here that also apply to vectorcore-IMS should be sent back there, and the
other way round. List every change against the source commit below.

## Local changes

- Import paths `vectorcore-ims/…` → `vectorcore-tas/…`.
- Removed the `Diameter` and `DiameterPeer` sections, `PeerConfigs`, `NewPool` and
  "diameter" from `CommonRestart` (the TAS had no Diameter yet). Copied back unchanged from
  the source commit on 2026-12-22 with internal/diameter, for Sh.
- Comments made neutral, so `internal/` names no network element (CLAUDE.md §6): the
  `ManagerOptions.New` example (was `&pcscf.Config{}`) and the `configtest` example (was
  `restoration.alternative_pcscf`).
- `sections.go` API `OPEN:` points to HANDOFF §7 (was §8: this repo's HANDOFF numbers its
  sections differently from vectorcore-IMS's). Comment only.
