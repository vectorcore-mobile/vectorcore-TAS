# Voicemail server

A program of its own (`voicemail`), usually on its own host. The TAS forwards calls to it as to any outside voicemail
server. Plan and design: [plans/m6-voicemail-server.md](plans/m6-voicemail-server.md). Every setting is explained in
`config/voicemail.example.yaml`.

**State, 2026-12-25:** works in the lab: takes a message, sends the message waiting SMS, and a user who calls their own number hears
their messages. Not yet tried there: message waiting over SIP, visual voicemail.

## What it does

- **Takes messages:** answers a forwarded call, plays the greeting, records after the tone. `#`, hanging up, silence or the
  longest length ends the message. `#` also skips the greeting.
- **Lets users listen:** a call to the voicemail address from the user's own phone opens their mailbox. It says how
  many messages there are: `1` plays the new ones, `2` the saved ones, `0` is for greeting and PIN. Keys during a message: `1` again,
  `2` save and next, `3` delete, `*` the one before, `0` greeting and PIN. After the last one comes the main menu.
- **Shows waiting messages on the phone** (MWI, TS 24.606): the phone subscribes, the server tells it of each change.
- **The same by SMS,** for phones that do not subscribe, if `message_waiting.sms.enabled` is on (below).
- **Shows the messages in a list on the phone** (visual voicemail, GSMA TS.46), if `visual_voicemail.enabled` is on (below).
- **From other phones,** with number and PIN, if `access.other_phones` is on.

## Setting it up

1. **Build:** `make build` makes `bin/voicemail`. Start it with `-c voicemail.yaml`; `-d` also logs to the console.
2. **Recordings:** copy `sounds/en-us-callie/voicemail` to the directory in `voicemail.prompts`. They are English and come from the FreeSWITCH
   project ([credit and licence](../sounds/README.md)). Or use your own: one file for each line of the table below, WAV, PCM 16 bit,
   mono, 16000 Hz. Without all of them the server does not start. The beep is built in.
3. **TAS:** `mmtel.voicemail.uri` is the address in `voicemail.addresses`. The mailbox is read from History-Info, or from
   `target=` when `mmtel.voicemail.target` is `number` or `uri`; both work.
4. **Core:** the address must lead to the server (a subdomain in DNS and in the I-CSCF's `ims.psi_subdomains`:
   [plans/m2-voicemail.md](plans/m2-voicemail.md) §4.1).
5. **iFCs:** one for listening and one for message waiting, both in [ifc.md](ifc.md).
   **Short code** (such as `*86`): the rule `voicemail` in `numbering.rules` of the TAS, with the address of step 3.
   **Own number:** with `mmtel.voicemail.own_number: true` on the TAS, users also get to their messages by calling their own number.
6. **DRA and HSS:** the DRA routes Sh (application 16777217) by realm, as for the TAS. The HSS must allow the server's realm to read
   public identities (Data-Reference 10).

## Web pages

At `api.listen`, with a browser: overview and counters, mailboxes (find, add and delete them; delete messages; remove a
PIN; go back to the standard greeting), settings and logs. Messages can be played there only with `api_listening: true`.

## Who may listen without a PIN

Only the user's own phone, known by `P-Served-User` with `sescase=orig` and `regstate=reg`, which the user's S-CSCF
adds when it sends the call by an originating iFC (RFC 5502; vectorcore-IMS: `isc.served_user_params`). It counts only from the servers in
`ims.s_cscf`; list every S-CSCF there, with its SIP port when an I-CSCF has the same address, and never an I-CSCF. Subscriptions to message
waiting are taken only from them, too. The caller number alone is not
enough: on a call from another network, that network sets it, and a false one would open anybody's mailbox.
`access.trust_asserted_identity` turns this protection off.

## Message waiting by SMS

For phones that do not subscribe over SIP. The server sends an SMS without text over SMPP 3.4 to the SMSC; the phone shows or
removes its voicemail sign and discards the message (TS 23.038 §4 group 1100, TS 23.040 §9.2.3.24.2).

- **On the SMSC:** an SMPP account for the server (`system_id`, password), which may bind as transmitter. The password goes in a file
  of its own (`smsc.password_file`), since the settings page shows the configuration.
- **When:** `delay` after a change, so listening to five messages makes one SMS. `when: not_subscribed` leaves out users with a
  subscribed phone. If the SMSC cannot be reached it is tried again, also after a restart.
- **Where to:** the number the mailbox was made with, else the user's first number. Users with only a SIP address get none.
- **Tested** against a simulated SMSC, and the message was run through the encoder of vectorcore-smsc (a944262), which keeps it
  unchanged. OPEN, lab: whether our phones show the sign, and what they do with the sender's number.
- SMPP v3.4 recommends its optional parameter `ms_msg_wait_facilities` for this (§5.2.19 note d). Not used: vectorcore-smsc does not read it.
- "Sent" means the SMSC took it, not that the phone has it: no delivery receipt is asked for.

## Visual voicemail

The phone lists the messages, plays and deletes them. The user turns it on in the phone, which then sends an SMS to the server, gets its
IMAP login back by SMS, and reads the messages over IMAP. What is built of TS.46, and why: [plans/m6.1-visual-voicemail.md](plans/m6.1-visual-voicemail.md).
**Not yet tried with a phone.**

**On the server** (`visual_voicemail`, `smsc`):

- `server`: a DNS name phones can ask on their data connection. It is also in the phone's user name, so do not change it later: phones
  would have to turn it off and on.
- `imap.certificate` and `key`: without them the messages go over the network unencrypted. The certificate must be for the name in
  `server` and signed by someone phones trust; Android checks both. Port 143 needs the right to use it (`CAP_NET_BIND_SERVICE`), or
  another port: the phone is told which.

**On the SMSC:** the server's SMPP account must be allowed to bind as transceiver, and SMS to `sms_number` must go to it (with
vectorcore-smsc: a routing rule).

**On the phone:** Android needs these carrier settings for your network. They come from a carrier app or from the phone's maker, not from
the network:

| Setting | Value |
|---|---|
| `vvm_type_string` | `vvm_type_omtp` |
| `vvm_destination_number_string` | `visual_voicemail.sms_number` |
| `vvm_port_number_int` | `visual_voicemail.sms_port` |
| `vvm_cellular_data_required_bool` | `true` if the server cannot be reached over Wi-Fi |

iPhones: Apple publishes nothing on this; do not count on it.

- A lost phone: "Turn off visual voicemail" on the mailbox's page makes its password worthless. Who has the SIM can turn it on again, so block
  the SIM, too.
- A phone with visual voicemail gets no message waiting SMS, unless `message_waiting.sms.when` is `always`.
- Whoever can read a user's SMS can read the IMAP password. TS.46 is made that way.

## Privacy

- Recordings and PINs (hashed) are files that only the program's user can read. They are not encrypted.
- `messages.keep_days` deletes messages, heard or not. How long they may be kept is a matter of your law.
- The API and the web pages have no login yet. They show who called whom; they give out the audio only with `api_listening: true`.
- **When a subscriber leaves,** delete their mailbox (`DELETE /api/v1/mailboxes/{id}`). A number that goes to another subscriber
  does not open the old mailbox, unless all identities of the old subscriber go to the new one.

## Recordings

The texts below are for your own recordings. Those in `sounds/` say the same in other words; for example, the greeting is "The person you are
trying to reach is not available. Record your message at the tone.", and a PIN is mostly called a password.

| File (`.wav`) | Text |
|---|---|
| `greeting` | The person you are calling is not available. Please leave a message after the tone. When you are done, hang up or press pound. |
| `mailbox-full` | The mailbox is full. No message can be left. Goodbye. |
| `message-saved` | Your message was saved. Goodbye. |
| `message-too-short` | No message was recorded. Goodbye. |
| `you-have` | You have |
| `new-message` | new message |
| `new-messages` | new messages |
| `and` | and |
| `saved-message` | saved message |
| `saved-messages` | saved messages |
| `listen-new` | To hear your new messages, press 1. |
| `listen-saved` | To hear your saved messages, press 2. |
| `main-menu` | For your greeting and PIN, press 0. |
| `no-messages` | You have no messages. |
| `message-from` | Message from |
| `unknown-caller` | an unknown number. |
| `message-menu` | To hear the message again, press 1. To save it and go on, press 2. To delete it, press 3. For the message before, press star. For your greeting and PIN, press 0. |
| `message-deleted` | Deleted. |
| `no-more-messages` | No more messages. |
| `settings-menu` | To hear your greeting, press 1. To record a new one, press 2. To go back to the standard greeting, press 3. To set your PIN, press 4. For the main menu, press star. |
| `record-greeting` | Record your greeting after the tone. When you are done, press pound. |
| `greeting-saved` | Your greeting was saved. |
| `greeting-not-saved` | Your greeting was not changed. |
| `greeting-standard` | Callers now hear the standard greeting. |
| `enter-mailbox` | Enter your phone number, then press pound. |
| `enter-pin` | Enter your PIN, then press pound. |
| `wrong-pin` | That was not right. |
| `new-pin` | Enter a new PIN, then press pound. |
| `repeat-pin` | Enter it again, then press pound. |
| `pin-saved` | Your PIN was saved. |
| `pin-not-saved` | Your PIN was not changed. It must have the right length, and be the same both times. |
| `error` | That is not possible now. Please try again later. |
| `goodbye` | Goodbye. |
| `0` to `19`, `20`, `30` to `90` | 28 files, one number each, for callers' numbers and to say how many messages there are (42 is `40` and `2`). |

The texts are proposals; other words and languages work as long as the keys stay the same.
