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

## Layout

| Folder | Contents |
|---|---|
| `cmd/tas` | The program: wiring only |
| `roles/tas` | The TAS core (a SIP proxy router) and its modules; sub-packages `numbering`, `cdiv` (call forwarding), `simservs` (users' settings documents), `store` (SQLite) |
| `api` | Management API: health, status, logs, settings, users' service settings, `/metrics` |
| `config` | Example configuration (`tas.example.yaml`) |
| `internal/` | SIP parser, transport, transactions, DNS, SDP, multipart bodies, config, logs, management API scaffolding; copied from vectorcore-IMS (see each `ORIGIN.md`) |
| `docs/` | Pinned specifications, quirks, differences from the Asterisk TAS |
| `testdata/` | Captures and fuzz seeds |
| `tools/` | `anonymize_pcap.py` for new captures |

## Build and test

Needs Go 1.26.

```
make build      # programs under cmd/ into bin/
make test       # gofmt, go vet, tests with the race detector
bin/tas -c config/tas.example.yaml -d   # run in the foreground, logging to the console
make fuzz       # fuzz tests, 30 s each
make clean      # removes bin/
```

## Licence

Apache 2.0, see [LICENSE](LICENSE).
