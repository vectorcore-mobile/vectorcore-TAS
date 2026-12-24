# Plan — XCAP authentication (GBA)

Taken up again 2026-12-24 (operator), after a hold from 2026-12-23: step 1, the phone test, comes first. Only its lab switch is built; the iPhone passed. The owner of an existing BSF
(KimTel-Core-BSF) offered it to us, also to publish under the VectorCore name; the operator has
the permission in writing (2026-12-23), so no licence file is needed from the owner. Path A of
step 2 is open. The four GBA documents are pinned (`docs/specs.md`).

Goal: a phone can only read and change its own settings, with any operator's HSS and BSF, from any APN.

## How it works
- The phone asks the TAS, gets a 401, proves itself to the BSF with its SIM, and asks again with a key (TS 24.109 §5.2). The TAS gets the same key from the BSF over Zn (TS 29.109 §5.2).
- Confirmed in the spec: `3gpp-gba` in User-Agent, which our iPhone captures show, means the phone supports this (TS 24.109 §5.2.1).

## Step 1: test the iPhone first (small, off by default)
- TAS lab switch `xcap.gba_probe` (built 2026-12-24, `roles/tas/ut/gbaprobe.go`): answer XCAP with the GBA 401 (realm `3GPP-bootstrapping@<XCAP host>`).
- Point DNS `bsf.mnc<MNC>.mcc<MCC>.pub.3gppnetwork.org` and `bsf.ims.mnc<MNC>.mcc<MCC>.pub.3gppnetwork.org` (USIM and ISIM forms, TS 23.003 §16.2) at a lab host and capture there.
- With those names on the TAS's own address, the log shows it: `gba probe: the phone asks the BSF`.
- Pass: the iPhone contacts the BSF. Fail: stop here and think again. Test the Nokia the same way.
- **iPhone: passed (lab, 2026-12-24, `temp/xcap/xcap_auth-02.pcap`).** 0.2 s after the 401 it sent
  `GET /` to `bsf.mnc<MNC>.mcc<MCC>.pub.3gppnetwork.org` (the USIM form) over plain HTTP, port 80,
  with an empty nonce and `username="<IMSI>@ims.mnc<MNC>.mcc<MCC>.3gppnetwork.org"` (TS 24.109 §4.2),
  `User-Agent: 3gpp-gba-tmpi`. It took algorithm MD5 with `qop="auth,auth-int"` in the 401. Not yet
  shown: the AKA exchange itself, and its answer to the TAS with the key.
- Nokia and Sonim: not tested.
- This also shows whether plain HTTP is enough. The captures use port 80, while TS 33.222 describes HTTPS; HTTPS needs a certificate the phones trust.

## Step 2: the BSF

**Path A chosen (operator, 2026-12-24).** Built as the separate repository `vectorcore-BSF`, derived from
KimTel-Core-BSF with credit to its owner, with the fixes of the review below. Logins that survive a restart
are left for later. It comes before the TAS side (step 4), so that a phone's whole login can be tested first.

- Ask: may we run it, may we use or copy the code and ship it to other operators, under what licence, is it tested with real phones?
- A, yes to all: review it, then use it or build on it.
- B, lab use only: test our TAS against it, and build our own later.
- C, no: build our own, as a separate program and repository: Ub to phones, Zh to the HSS, Zn to the TAS.
- The TAS work is the same in all three, because Zn is a standard interface.

### Review of KimTel-Core-BSF (commit 2116635, 2026-12-23)
Recommended: use it as the start of a separate `vectorcore-BSF`. Ub, Zh and Zn are there and its tests pass. Tried by its owner with A33 phones; no iPhone test and no complete run on a real phone is recorded.

To fix first:
- Zn checks the NAF-Id but not which NAF (Origin-Host) sends it (TS 29.109: the BSF "shall check if this NAF-Id is allowed to be used for the NAF").
- No limit on unauthenticated Ub requests; each one costs an HSS vector and moves the SQN.
- An unknown user is recognised only by 5001; Zh uses 5401 (TS 29.109 §6.2.2.1), which our HSS sends.
- An answer without `qop=auth-int` (TS 24.109 §4.2) or with another `uri` is accepted.

Missing for a product: YAML config, a second DRA connection and SCTP, sessions that survive a restart, fuzz tests, direct tests of the Ub package.

The owner's fork of vectorcore-hss (branch `zh-gba`, 0181fed3) builds the GUSS that step 3 needs, with GSID 0 (unspecific service). It takes the identities from the MSISDN only: check against how our HSS lists them. Our HSS has the re-synchronisation already.

## Step 3: the HSS (vectorcore-hss; needs your OK before any change)
- Already there: Zh authentication with SIM vectors and re-synchronisation.
- Missing: the user security settings (GUSS). They carry the user's public identities, which is how the TAS learns whose settings a phone may touch. Build them from the IMS subscriber's identities.
- Missing: a list of realms allowed to use Zh, as Sh has. I found no such check, and Zh hands out SIM vectors.
- To check: the answer returns the IMSI as User-Name where the spec says IMPI.
- Not needed now: GBA Push, 2G GBA, SIP Digest vectors, GUSS timestamps.

## Step 4: the TAS
- `xcap.authentication`: `none` (as today), `gba`, `proxy` (trust the operator's own proxy and its X-3GPP-Asserted-Identity, TS 24.623 §5.2.3.2), later perhaps `digest`.
- Zn client on our Diameter stack, 401 and digest check, keys kept until they expire. BSF unreachable: refuse, never let through.
- Settings belong to one of the user's identities: go on. If not: 403.
- Tests with a stand-in BSF, a fuzz test for the Authorization header, counters, manual chapter.

## Step 5: lab test
- iPhone changes its own forwarding: works. A request for another user: 403. Expired key: the phone renews by itself.

## Open questions
- Which service number (GSID) to ask the BSF for: TS 29.109 Annex B lists none for XCAP. Suggested: a config value.
- An operator whose HSS sends no GUSS: Zn may give only the private identity. How do we find the public ones?
- Should `gba` become the default once it works?
