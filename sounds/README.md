# Recordings

`en-us-callie/voicemail`: what the voicemail server says. `en-us-callie/announcements`: what the TAS tells callers whose call failed.
WAV, 16 bit, mono, 16000 Hz. Your own recordings can take their place: the names and texts are in
[../docs/voicemail.md](../docs/voicemail.md).

## Credit and licence

The recordings are the English "Callie" sounds of the [FreeSWITCH](https://freeswitch.org) project, version 1.0.53
(<https://files.freeswitch.org/releases/sounds/>, <https://github.com/freeswitch/freeswitch-sounds>), Copyright 2008-2012
Michael Collins, licensed under the Creative Commons Attribution 3.0 Unported License (CC BY 3.0):
[en-us-callie/LICENSE](en-us-callie/LICENSE).

**They were changed:** cut, joined to other sentences, and two made louder. [build.py](build.py) shows exactly how, and makes the files
again from the original archive.

Keep this file and the licence with the recordings when you pass them on. Callers need not be told.
