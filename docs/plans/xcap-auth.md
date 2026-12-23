# Plan — XCAP authentication (GBA): on hold

On hold since 2026-12-23 (operator). Nothing is built. The owner of an existing BSF
(KimTel-Core-BSF) offered on 2026-12-23 to let us publish it under the VectorCore name, so path A
of step 2 looks open. Still to do: a licence in writing, and a review of the code. The four GBA
documents are not pinned yet.

Goal: a phone can only read and change its own settings, with any operator's HSS and BSF, from any APN. Nothing is built until you say so.

## How it works
- The phone asks the TAS, gets a 401, proves itself to the BSF with its SIM, and asks again with a key (TS 24.109 §5.2). The TAS gets the same key from the BSF over Zn (TS 29.109 §5.2).
- Confirmed in the spec: `3gpp-gba` in User-Agent, which our iPhone captures show, means the phone supports this (TS 24.109 §5.2.1).

## Step 1: test the iPhone first (small, off by default)
- TAS lab switch: answer XCAP with the GBA 401 (realm `3GPP-bootstrapping@<XCAP host>`).
- Point DNS `bsf.mnc<MNC>.mcc<MCC>.pub.3gppnetwork.org` and `bsf.ims.mnc<MNC>.mcc<MCC>.pub.3gppnetwork.org` (USIM and ISIM forms, TS 23.003 §16.2) at a lab host and capture there.
- Pass: the iPhone contacts the BSF. Fail: stop here and think again. Test the Nokia the same way.
- This also shows whether plain HTTP is enough. The captures use port 80, while TS 33.222 describes HTTPS; HTTPS needs a certificate the phones trust.

## Step 2: the BSF (your question to the owner decides)
- Ask: may we run it, may we use or copy the code and ship it to other operators, under what licence, is it tested with real phones?
- A, yes to all: review it, then use it or build on it.
- B, lab use only: test our TAS against it, and build our own later.
- C, no: build our own, as a separate program and repository: Ub to phones, Zh to the HSS, Zn to the TAS.
- The TAS work is the same in all three, because Zn is a standard interface.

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

## Before building
- Pin TS 24.109, 29.109, 33.220 and 33.222 (Rel-17) in `docs/specs.md`.
