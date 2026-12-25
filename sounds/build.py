#!/usr/bin/env python3
"""Makes the recordings in sounds/en-us-callie from those of FreeSWITCH.

Usage: python3 sounds/build.py <freeswitch-sounds-en-us-callie-16000-1.0.53.tar.gz>

The archive: https://files.freeswitch.org/releases/sounds/ . The recordings are by the
FreeSWITCH project, CC BY 3.0 (sounds/en-us-callie/LICENSE); here they are cut, joined, and two made louder.
Needs only Python. The result is the same each time and is committed.
"""
import array
import hashlib
import sys
import tarfile
import wave
from pathlib import Path

SHA256 = "3540235ed8ed86a3ec97d98225940f4c6bc665f917da4b3f2e1ddf99fc41cdea"
RATE = 16000
OUT = Path(__file__).resolve().parent / "en-us-callie"

# A part is a file of the archive, or (file, from, to) in seconds; the cuts are in pauses
# of the speaker. A number is a pause in seconds.
NOT_AVAILABLE = ("voicemail/vm-not_available_no_voicemail", 0, 2.37)  # "... and does not have voicemail"
GOODBYE = "voicemail/vm-goodbye"
SHORT, LONG = 0.25, 0.5


def key(what, k):
    return [what, 0.1, "voicemail/vm-press", 0.05, "digits/" + k, LONG]


VOICEMAIL = {
    "greeting": [NOT_AVAILABLE, LONG, ("voicemail/vm-record_message", 0, 1.62), SHORT],
    "mailbox-full": ["voicemail/vm-mailbox_full", SHORT, GOODBYE],
    "message-saved": ["ivr/ivr-recording_saved", SHORT, GOODBYE],
    "message-too-short": [("voicemail/vm-too-small", 0, 2.8), SHORT, GOODBYE],
    "you-have": ["voicemail/vm-you_have", 0.05],
    "new-message": [0.05, "voicemail/vm-new", 0.05, "voicemail/vm-message", SHORT],
    "new-messages": [0.05, "voicemail/vm-new", 0.05, "voicemail/vm-messages", SHORT],
    "and": ["currency/and", 0.05],
    "saved-message": [0.05, "voicemail/vm-saved", 0.05, "voicemail/vm-message", SHORT],
    "saved-messages": [0.05, "voicemail/vm-saved", 0.05, "voicemail/vm-messages", SHORT],
    "listen-new": [SHORT] + key("voicemail/vm-listen_new", "1"),
    "listen-saved": key("voicemail/vm-listen_saved", "2"),
    "main-menu": key("voicemail/vm-advanced", "0"),
    "no-messages": ["voicemail/vm-you_have", 0.05, "digits/0", 0.05, "voicemail/vm-messages", LONG],
    "message-from": ["voicemail/vm-message_from", 0.1],
    "unknown-caller": ["ivr/ivr-anonymous_caller", SHORT],
    "message-menu": key("voicemail/vm-repeat_message", "1") + key("voicemail/vm-save_message", "2") + key("voicemail/vm-delete_message", "3")
    + key("voicemail/vm-play_previous_message", "star") + key("voicemail/vm-advanced", "0"),
    "message-deleted": ["voicemail/vm-message", 0.05, "voicemail/vm-deleted", LONG],
    "no-more-messages": ["voicemail/vm-no_more_messages", LONG],
    "settings-menu": key("voicemail/vm-listen_to_greeting", "1") + key("voicemail/vm-to_record_greeting", "2")
    + key("voicemail/vm-delete_greeting", "3") + key("voicemail/vm-change_password", "4") + key("voicemail/vm-main_menu", "star"),
    "record-greeting": [("voicemail/vm-record_greeting", 0, 1.55), LONG, "ivr/ivr-finished_pound_hash_key", SHORT],
    "greeting-saved": ["voicemail/vm-greeting", 0.05, "voicemail/vm-saved", LONG],
    "greeting-not-saved": ["voicemail/vm-too-small", LONG],
    "greeting-standard": ["voicemail/vm-greeting", 0.05, "voicemail/vm-deleted", LONG],
    "enter-mailbox": ["ivr/ivr-please_enter_the_phone_number", 0.1, "ivr/ivr-followed_by_pound"],
    "enter-pin": ["voicemail/vm-enter_pass", 0.05, "digits/pound"],
    "wrong-pin": ["voicemail/vm-fail_auth", LONG],
    "new-pin": ["voicemail/vm-enter_new_pin"],
    "repeat-pin": ["ivr/ivr-please_reenter_your_pin"],
    "pin-saved": ["voicemail/vm-password_has_been_changed", LONG],
    "pin-not-saved": ["ivr/ivr-that_was_an_invalid_entry", LONG],
    "error": ["misc/error", LONG],
    "goodbye": [GOODBYE, SHORT],
} | {str(d): [f"digits/{d}"] for d in [*range(20), *range(20, 100, 10)]}

# The messages of config/tas.example.yaml. None of FreeSWITCH's says that the credit is
# used up (no-credit). Each is played one or more times, so it ends with a pause.
ANNOUNCEMENTS = {
    "cannot-be-completed": ["ivr/ivr-call_cannot_be_completed_as_dialed", SHORT, "ivr/ivr-please_check_number_try_again", 1.0],
    "not-available": [NOT_AVAILABLE, LONG, ("voicemail/vm-mailbox_full", 1.45, None), 1.0],
    "outgoing-barred": ["ivr/ivr-not_have_permission", 1.0],
    "anonymous-refused": ["ivr/ivr-not_accept_anonymous_calls", 1.0],
}


def read(tar, part):
    name, start, end = part if isinstance(part, tuple) else (part, 0, None)
    folder, file = name.split("/")
    with wave.open(tar.extractfile(f"en/us/callie/{folder}/16000/{file}.wav")) as w:
        if (w.getnchannels(), w.getsampwidth(), w.getframerate()) != (1, 2, RATE):
            sys.exit(f"{name}: not 16 bit, mono, {RATE} Hz")
        a = array.array("h", w.readframes(w.getnframes()))
    if sys.byteorder == "big":
        a.byteswap()
    # Two of them, vm-listen_to_greeting and vm-delete_greeting, are far quieter than the rest.
    peak = max(abs(v) for v in a)
    if peak < 1500:
        a = array.array("h", (v * 4500 // peak for v in a))
    fade = RATE // 100
    first, last = int(start * RATE), len(a) if end is None else int(end * RATE)
    a = a[first:last]
    for i in range(fade):  # no click where it was cut
        if first > 0:
            a[i] = a[i] * i // fade
        if end is not None:
            a[-1 - i] = a[-1 - i] * i // fade
    return a


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    path = Path(sys.argv[1])
    if hashlib.sha256(path.read_bytes()).hexdigest() != SHA256:
        sys.exit(f"{path}: not the archive this was made for (1.0.53)")
    with tarfile.open(path) as tar:
        for folder, files in (("voicemail", VOICEMAIL), ("announcements", ANNOUNCEMENTS)):
            (OUT / folder).mkdir(parents=True, exist_ok=True)
            for name, parts in files.items():
                out = array.array("h")
                for p in parts:
                    out.extend([0] * int(p * RATE) if isinstance(p, float) else read(tar, p))
                if sys.byteorder == "big":
                    out.byteswap()
                with wave.open(str(OUT / folder / (name + ".wav")), "wb") as w:
                    w.setnchannels(1)
                    w.setsampwidth(2)
                    w.setframerate(RATE)
                    w.writeframes(out.tobytes())


main()
