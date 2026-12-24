# ORIGIN — internal/gba

- `gba.go`: source repo vectorcore-BSF, `internal/gba`, commit 1bf7615 (2026-12-24); there derived from
  KimTel-Core-BSF (github.com/itskimffs/KimTel-Core-BSF, commit 2116635) by itskimffs, used with permission
- Copied: 2026-12-24, for `cmd/xcapcheck`
- `usim.go`: written here after the formulas of TS 35.206 §4.1 quoted in vectorcore-hss `internal/crypto/milenage.go`
  (commit 261bfcb), and checked with its test data
- `ue.go`: written here

## Local changes

- `KsNAF` takes CK, IK and the server's name; `Ks`, `NAFID` and `BTID` are left out. New: `Password`.
