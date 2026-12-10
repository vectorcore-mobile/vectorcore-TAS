# vectorcore-tas

> [!WARNING]
> **Not yet usable.** Milestone 0 (skeleton): the `tas` program starts, answers SIP OPTIONS,
> refuses every other request and serves a health/status API. No module runs yet
> (plan: [docs/plans/m0-m1.md](docs/plans/m0-m1.md)).

The telephony application server (TAS) for the VectorCore IMS, written in Go. It sits behind
the S-CSCF of [vectorcore-IMS](https://github.com/vectorcore-mobile/vectorcore-IMS) and is
reached over ISC, by initial filter criteria (iFC) in each user's profile.

Planned modules, each with its own on/off setting and its own iFC:

| Module | Side | Does | Source |
|---|---|---|---|
| Local numbering | Originating | Turns local numbers and short codes into E.164 numbers | TS 23.228 §4.2.2, TS 24.229 §5.7.1.7 |
| MMTel services | Both | Call forwarding, barring, caller ID, call waiting, hold, conference, transfer | TS 24.173 and the per-service documents |
| Caller ID dips (CNAM) | Terminating | Puts the caller's name on incoming calls from outside the network | ATIS; the CNAM provider's interface |

Behaviour follows 3GPP Release 17, with the versions pinned in [docs/specs.md](docs/specs.md).

## Layout

| Folder | Contents |
|---|---|
| `cmd/tas` | The program: wiring only |
| `roles/tas` | The TAS core; the modules come under it |
| `api` | Management API: health, status, logs, settings, `/metrics` |
| `config` | Example configuration (`tas.example.yaml`) |
| `internal/` | SIP parser, transport, transactions, DNS, SDP, multipart bodies, config, logs, management API scaffolding; copied from vectorcore-IMS (see each `ORIGIN.md`) |
| `docs/` | Pinned specifications, quirks, differences from the Asterisk TAS |
| `testdata/` | Captures and fuzz seeds |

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
