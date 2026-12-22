# vectorcore-tas

> [!WARNING]
> **Early.** Milestones 0 and 1 (local numbering) work in the lab. Milestone 2.1, call
> forwarding, is built and not yet lab-tested (plans: [docs/plans/m0-m1.md](docs/plans/m0-m1.md),
> [docs/plans/m2.md](docs/plans/m2.md); iFC: [docs/ifc.md](docs/ifc.md)).

The telephony application server (TAS) for the VectorCore IMS, written in Go. It sits behind
the S-CSCF of [vectorcore-IMS](https://github.com/vectorcore-mobile/vectorcore-IMS) and is
reached over ISC, by initial filter criteria (iFC) in each user's profile.

Planned modules, each with its own on/off setting and its own iFC:

| Module | Side | Does | Source |
|---|---|---|---|
| Local numbering (built) | Originating | Turns local numbers and short codes into E.164 numbers or service URIs | TS 23.228 §4.2.2, TS 24.229 §5.7.1.7 |
| MMTel services (call forwarding built) | Both | Call forwarding, barring, caller ID, call waiting, hold, conference, transfer | TS 24.173 and the per-service documents |
| Caller ID dips (CNAM) | Terminating | Puts the caller's name on incoming calls from outside the network | ATIS; the CNAM provider's interface |

Behaviour follows 3GPP Release 17, with the versions pinned in [docs/specs.md](docs/specs.md).

The [operator manual (PDF)](docs/manual/VectorCore-TAS-Manual.pdf) explains every setting, the web UI,
local numbering and call forwarding, with call flows, iFCs and troubleshooting.

## Layout

| Folder | Contents |
|---|---|
| `cmd/tas` | The program: wiring only |
| `roles/tas` | The TAS core (a SIP proxy router) and its modules; sub-packages `numbering`, `cdiv` (call forwarding), `simservs` (users' settings documents), `store` (users' settings in the HSS over Sh) |
| `api` | Management API: health, status, logs, settings, users' service settings, `/metrics` |
| `web` | Web UI (React), embedded in the program: overview, call forwarding settings with a trial call, settings, logs. Built output in `web/dist` is committed |
| `config` | Example configuration (`tas.example.yaml`) |
| `internal/` | SIP parser, transport, transactions, DNS, SDP, multipart bodies, Diameter, config, logs, management API scaffolding, copied from vectorcore-IMS (see each `ORIGIN.md`); `sh`, the Sh interface for repository data (TS 29.328/29.329) |
| `docs/` | Pinned specifications, quirks, differences from the Asterisk TAS, operator manual (`docs/manual`: the PDF and `build.py`, which builds it from `config/tas.example.yaml`) |
| `testdata/` | Captures and fuzz seeds |
| `tools/` | `anonymize_pcap.py` for new captures |

## Build and test

Needs Go 1.26; changing the web UI also needs Node (24 used).

```
make build      # programs under cmd/ into bin/, with the committed web UI
make test       # gofmt, go vet, tests with the race detector
bin/tas -c config/tas.example.yaml -d   # run in the foreground, logging to the console
make web        # rebuild the web UI: API description, TypeScript types, UI tests, web/dist
make manual     # rebuild docs/manual/VectorCore-TAS-Manual.pdf (needs Python with reportlab)
make fuzz       # fuzz tests, 30 s each
make clean      # removes bin/
```

The web UI is served on the API address (`api.listen`), at `/`. For work on the UI,
`cd web && npm run dev` serves it with live reload and sends `/api` to a TAS on
127.0.0.1:8085.

> [!CAUTION]
> The API and the UI have no login yet: anyone who reaches `api.listen` can read and change
> every user's call forwarding. Keep it on a management network.

## Licence

Apache 2.0, see [LICENSE](LICENSE).
