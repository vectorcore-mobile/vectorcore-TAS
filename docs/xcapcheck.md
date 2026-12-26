# xcapcheck: is each user's XCAP document closed to the others?

`xcapcheck` acts as a phone with a test SIM. It logs in at the BSF (Ub, TS 24.109 §4), then asks the XCAP
server for its own settings, which it must get, and for another user's, which must be refused with 409
(TS 24.623 §6.2). A phone never asks for another user's settings, so phones cannot test this.

Run it in every new network with `xcap.authentication: gba`. With `xcap.gba.users_from: sh` the protection
depends on the HSS: one that does not check the private identity (TS 29.328 §6.1.1.1 step 2a) lets every SIM
into every user's settings.

**It changes nothing.** It tries a PUT and a DELETE on the other user's settings, with a condition
(`If-Match`) that no document meets: a server that does not refuse the user answers 412 and changes nothing.

## Use

1. In the HSS, make a test subscriber with SIM keys of its own (Milenage, standard constants), a private
   identity and a number. No SIM card is needed. The other user must exist too: an unknown one gives 404,
   which proves nothing.
2. Copy `config/xcapcheck.example.yaml` and fill it in. It holds SIM keys: only for the test subscriber, and
   readable by you alone (`chmod 600`).
3. Run it on a host that `xcap.allowed_sources` (TAS) and `ub.allowed_sources` (BSF) both allow. Add its
   address for the test, and take it out afterwards.
4. `xcapcheck -c xcapcheck.yaml`. The exit code is 0 when all passed, 1 when not, 2 for a wrong configuration.
5. Delete the file and the test subscriber's keys when they are no longer needed.

Each run costs one authentication vector in the HSS and counts toward the BSF's `ub.limits`.

The simulated SIM checks the network's proof (AUTN) but keeps no sequence number, so it never asks for
resynchronisation.
