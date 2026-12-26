# CGRateS as the OCS for the TAS

An example of [CGRateS](https://github.com/cgrates/cgrates) as the online charging system (OCS)
behind the TAS's charging module. Any OCS that speaks Ro (3GPP TS 32.299) with CC-Time works; this
one is what the module was tested with.

| File | What |
|---|---|
| `diameter_agent.json` | CGRateS configuration: the Diameter listener and the rules: three for calls, one for the balance |
| `tariff/` | Example rates: numbers that start with 1 cost 0.06 a minute, SIP addresses are free |
| `load.sh` | Loads the rates and sets one prepaid and one postpaid account |
| `balance.sh` | Only for USSD codes with `{balance}`: lets CGRateS tell a balance |

**Tested with** CGRateS v0.11.0~dev, commit 64f094565089, on 2026-12-23: these files on a
development machine, with the TAS's Ro client; the same rules in the lab, through a DRA, with calls
between phones. Another version may need changes.

## Set it up

1. CGRateS needs its rating, sessions, chargers and CDR services on (`rals`, `sessions`, `chargers`,
   `cdrs`, `apiers`), connected to each other; its documentation covers this. It also needs exactly one
   charger profile that matches the calls. List those there are:

   ```
   curl -s http://127.0.0.1:2080/jsonrpc -H 'Content-Type: application/json' \
     -d '{"id":1,"method":"APIerSv1.GetChargerProfileIDs","params":[{"Tenant":"cgrates.org"}]}'
   ```

   Only when there is none (`NOT_FOUND`), make one:

   ```
   curl -s http://127.0.0.1:2080/jsonrpc -H 'Content-Type: application/json' \
     -d '{"id":1,"method":"APIerSv1.SetChargerProfile","params":[{"Tenant":"cgrates.org","ID":"DEFAULT","RunID":"*default","AttributeIDs":["*none"],"Weight":0}]}'
   ```
2. Copy `diameter_agent.json` into the CGRateS configuration folder (`/etc/cgrates`). In it change:
   - `listeners`: the server's address; `sctp` or `tcp`, as the TAS or the DRA connects;
   - `origin_host` and `origin_realm`: the OCS's Diameter name and realm.

   If CGRateS serves other Diameter services already, such as data or SMS, copy only the three rules
   `ims_init`, `ims_update` and `ims_terminate` into its `request_processors`.
3. Set `sessions.channel_sync_interval` to `"0"`. The example does, but a file read later may set it
   again, so check after the restart:

   ```
   curl -s http://127.0.0.1:2080/jsonrpc -H 'Content-Type: application/json' \
     -d '{"id":1,"method":"ConfigSv1.GetConfig","params":[{"Tenant":"cgrates.org","Sections":["sessions"]}]}' |
     grep -o '"channel_sync_interval":"[^"]*"'
   ```

   **With any other value calls are charged twice**; see below.
4. Restart CGRateS.
5. Put this folder where CGRateS's own user can read it (not under `/root`), and load the rates and
   two accounts:

   ```
   PREPAID=15550100001 POSTPAID=15550100002 CREDIT=10 sh load.sh
   ```

   Every line must say `ok`. Change `tariff/` for real rates.
6. On the TAS set `charging.enabled: true` and `charging.ocs.realm` to the OCS's realm. The Diameter
   connection to the OCS, or to a DRA that leads there, is in the `diameter` section. A DRA routes by
   realm and application 4.
7. Give the users the charging iFC ([docs/ifc.md](../ifc.md), Charging).

The TAS's Charging page then shows the OCS as answering after the first call.

## The balance by USSD

For a code such as `*225#` with `{balance}` in its text (`ussd.codes` on the TAS). Tested on 2026-12-26 on a
development machine, not yet in the lab.

1. CGRateS needs the rule `ims_balance` and `attributes.apiers_conns`, both in `diameter_agent.json`. If you copy only the rules
   into your own configuration, add `"apiers_conns": ["*localhost"]` to its `attributes` section too. Restart CGRateS.
2. Run `sh balance.sh` once.

- The rule answers a one time event with Requested-Action CHECK_BALANCE (RFC 4006 §6.2) with `Remaining-Balance` (TS 32.299
  §7.2.172). It reserves and charges nothing, and makes no call record.
- The amount is the sum of the account's `*monetary` balances that have not expired. During a call it is lower by what is reserved.
- `Currency-Code` is a fixed 840 (USD, ISO 4217). For another currency change it in the rule, and `ussd.balance.currency` on the TAS.
- No account: 5030. An account that never had a balance, or a missing `balance.sh`: 2001 without an amount. The phone then shows
  the text `ussd.balance.unavailable`, and the TAS logs why.

## Accounts

- An account is the user's number, digits only, without the `+`. A user with the charging iFC and no
  account cannot call.
- **Prepaid or postpaid** is the account's `AllowNegative`: false, the calls stop at zero; true, they
  go on. The TAS does not know the difference.
- Do not use CGRateS's `*postpaid` request type: it does not add up the time of a call's several
  requests and records 0 seconds. The rules use `*prepaid` for everybody.
- `SetBalance` with the value 0 is ignored. For "no credit" in a test set a value below the price of
  a second, such as 0.0005.

## What the rules do

- The TAS asks for time when a call starts, when it is answered, before the time runs out, and at the
  end (`charging.request_time`, `renew_before`).
- `Subscription-Id` with the number (E.164) is the account; `Called-Party-Address` without scheme,
  `+`, host and parameters is the destination.
- Two kinds of request, told apart by Service-Context-Id: `32260@3gpp.org`, the caller pays for the
  call; `32275@3gpp.org`, a user who forwarded the call pays for that part.
- The answers: 2001 and CC-Time; less time than was asked for comes with Final-Unit-Indication, and
  the TAS ends the call when it is used up; no credit: 4012 for the service; no account: 5030; no
  rate for the number: 5031; anything else: 5012.
- A session without news for 10 minutes is closed (`*sessionsTTL`), so that a call the TAS lost does
  not hold money. Keep it longer than the TAS's `charging.request_time` and any ringing.

## Known problems of CGRateS

Seen in the version above.

- **Calls charged twice (`channel_sync_interval`).** Every so often CGRateS asks its clients for their
  open calls and closes the sessions they do not name. Its Diameter agent cannot answer, so every open
  Diameter session is closed and charged for the time last granted, data sessions too. The call's next
  request opens a second session, which is charged for the whole call. The TAS then logs
  `ro final request not accepted` with result 5012. Set it to `"0"`.
- **A call in progress when CGRateS stops** is forgotten: no call record, and the time last reserved
  (at most `charging.request_time`) stays charged. The TAS ends the call at its next request, unless
  `charging.failure_handling` is `continue`.
- **It cannot end a call at once.** Its Abort-Session-Request has the wrong command code. A call whose
  credit runs out still ends in time, with the last grant.
- In its call records the answer time is that of the INVITE; the duration and the cost are right.
