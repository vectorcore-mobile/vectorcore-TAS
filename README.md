# vectorcore-tas

> [!WARNING]
> **Early.** Tested only in our lab so far.

**Working in the lab**

- Local numbering (M0, M1)
- Call forwarding, with voicemail as the default (M2.1)
- Users' settings in the HSS over Sh, and the phones' own settings over XCAP, with an iPhone (M2.2)
- Communication barring, incoming and outgoing (M2.4)
- Conference calls (M2.6)
- Online charging over Ro, with CGRateS (M4)
- Voicemail server (M6): taking messages, listening by phone, message waiting by SMS
- USSD codes over IMS: `*135#` shows the user's own number (with a Sonim; the iPhones and the Nokia tried do not get an answer)

**Built, not yet tried in the lab**

- Announcements (M5)
- USSD: the user's balance from the OCS (`*225#`)
- Voicemail server (M6): message waiting over SIP, visual voicemail

Plans are in [docs/plans/](docs/plans/), the roadmap in [docs/roadmap.md](docs/roadmap.md), the iFCs in
[docs/ifc.md](docs/ifc.md).

The telephony application server (TAS) for the VectorCore IMS, written in Go. It sits behind
the S-CSCF of [vectorcore-IMS](https://github.com/vectorcore-mobile/vectorcore-IMS) and is
reached over ISC, by initial filter criteria (iFC) in each user's profile.

The modules, each with its own on/off setting and its own iFC:

| Module | Side | Does | Source |
|---|---|---|---|
| Local numbering (built) | Originating | Turns local numbers and short codes into E.164 numbers or service URIs | TS 23.228 §4.2.2, TS 24.229 §5.7.1.7 |
| MMTel services (call forwarding, barring, call waiting and conference built) | Both | Call forwarding (with voicemail as the default target), barring, caller ID, call waiting, hold, conference, transfer | TS 24.173 and the per-service documents |
| XCAP (built) | Phones, over HTTP | The phones' own settings over Ut: call forwarding, call waiting, Show My Caller ID | TS 24.623, RFC 4825 |
| Charging (built) | Originating and forwarding | Online charging over Ro: asks the OCS before a call goes on and ends it when the credit is used up ([CGRateS example](docs/cgrates/README.md)) | TS 32.260, TS 32.275, TS 32.299, RFC 4006 |
| Announcements (built, not lab-tested) | Originating | Plays a message to a caller whose call failed, before the error ([plan](docs/plans/m5-announcements.md)) | TS 24.628 |
| USSD (built) | Originating | Answers codes such as `*135#` with a text from the configuration, with the user's own number or their balance from the OCS | TS 24.390, RFC 6086, TS 32.299 |
| Caller ID dips (CNAM; not built) | Terminating | Puts the caller's name on incoming calls from outside the network | ATIS; the CNAM provider's interface |

Users' settings are kept in the HSS as Sh repository data (TS 29.364), so the phone (XCAP), the
web UI and the API all change the same document.

**The voicemail server** (`cmd/voicemail`) is a program of its own in this repository: it takes messages, plays them by phone,
shows waiting messages (SIP and SMS), and has visual voicemail, an API and web pages. Setup:
[docs/voicemail.md](docs/voicemail.md). An outside server (Asterisk, for example) works as well. To the TAS either is a forwarding target:
every user forwards to it on the conditions in `mmtel.voicemail.defaults` unless their own rules
say otherwise; the mailbox is named in History-Info (and optionally RFC 4458 `target`). Message
waiting goes between the phone and the voicemail server by its own iFC
([docs/plans/m2-voicemail.md](docs/plans/m2-voicemail.md)).

**XCAP** runs on its own listener (`xcap.listen`, port 80 by default), where the phones' XCAP
host name must point in DNS. iPhones need the quirk `xcap.quirks.document_type_for_elements`
([docs/quirks.md](docs/quirks.md)).

Behaviour follows 3GPP Release 17, with the versions pinned in [docs/specs.md](docs/specs.md).

The [operator manual (PDF)](docs/manual/VectorCore-TAS-Manual.pdf) explains every setting, the web UI,
local numbering, call forwarding, charging, announcements, USSD codes, XCAP with its login, and the voicemail server, with call flows,
iFCs and troubleshooting.

## Layout

| Folder | Contents |
|---|---|
| `cmd/tas`, `cmd/voicemail` | The programs: wiring only |
| `cmd/xcapcheck` | Tests the XCAP login as a phone would ([docs/xcapcheck.md](docs/xcapcheck.md)) |
| `roles/tas` | The TAS core (a SIP proxy router) and its modules; sub-packages `numbering`, `cdiv` (call forwarding), `simservs` (users' settings documents), `store` (users' settings in the HSS over Sh), `ut` (the XCAP server), `conference` (conference calls), `announce` (announcements), `ussd` (USSD codes), `quirks` |
| `roles/voicemail` | The voicemail server; `mailbox` keeps the messages |
| `sounds/` | Recordings for the voicemail server and the announcements, in English ([credit and licence](sounds/README.md)) |
| `api` | Management API: health, status, logs, settings, users' service settings, conferences, charged calls, `/metrics` |
| `web` | Web UI (React), embedded in the program: overview, call forwarding settings with a trial call, conferences, charging, settings, logs. Built output in `web/dist` is committed. `web/voicemail`: the voicemail server's pages |
| `config` | Example configurations (`tas.example.yaml`, `voicemail.example.yaml`) |
| `internal/` | SIP parser, transport, transactions, DNS, SDP, multipart bodies, Diameter, config, logs, management API scaffolding, copied from vectorcore-IMS (see each `ORIGIN.md`); `sh`, the Sh interface for repository data (TS 29.328/29.329); `xcap`, XCAP URIs and element operations (RFC 4825); `ua`, calls that end in the TAS; `mixer`, audio: conferences, recordings, keys; `smpp`, SMS to and from an SMSC; `imap`, the IMAP server for visual voicemail |
| `docs/` | Pinned specifications, quirks, differences from the Asterisk TAS, CGRateS example (`docs/cgrates`), operator manual (`docs/manual`: the PDF and `build.py`, which builds it from `config/tas.example.yaml`) |
| `testdata/` | Captures and fuzz seeds |
| `tools/` | `anonymize_pcap.py` for new captures |

## Build and test

Needs Go 1.26; changing the web UI also needs Node (24 used).

```
make build      # programs under cmd/ into bin/, with the committed web UI
make test       # gofmt, go vet, tests with the race detector
bin/tas -c config/tas.example.yaml -d   # run in the foreground, logging to the console
bin/voicemail -c voicemail.yaml -d      # the voicemail server; needs its recordings (docs/voicemail.md)
make web        # rebuild the web UI: API description, TypeScript types, UI tests, web/dist
make manual     # rebuild docs/manual/VectorCore-TAS-Manual.pdf (needs Python with reportlab)
make fuzz       # fuzz tests, 30 s each
make clean      # removes bin/
```

The web UI is served on the API address (`api.listen`), at `/`. For work on the UI,
`cd web && npm run dev` serves it with live reload and sends `/api` to a TAS on
127.0.0.1:8085. The voicemail server has its own pages (`web/voicemail`): `npm run dev:voicemail`, API on 127.0.0.1:8086.

> [!CAUTION]
> The API and the UI have no login yet: anyone who reaches `api.listen` can read and change
> every user's call forwarding. The voicemail server's are open too. Keep both on a management
> network. XCAP asks phones to log in only with `xcap.authentication: gba`; with `none`, any phone in
> `xcap.allowed_sources` can change any user's settings, so list only the phones' address ranges.

## Licence

Apache 2.0, see [LICENSE](LICENSE).

`internal/digest` (HTTP Digest, for the phones' XCAP login) is derived from
[KimTel-Core-BSF](https://github.com/itskimffs/KimTel-Core-BSF) by
[itskimffs](https://github.com/itskimffs), used with permission.

The recordings in `sounds/` are made from the English "Callie" sounds of the
[FreeSWITCH](https://freeswitch.org) project, Copyright 2008-2012 Michael Collins, licensed under
[CC BY 3.0](sounds/en-us-callie/LICENSE), not Apache 2.0. They were cut and joined: see [sounds/README.md](sounds/README.md).
