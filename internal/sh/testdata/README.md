# internal/sh test data

`ShDataType_Rel17.xsd` is the Sh-Data schema of TS 29.328 V17.5.0 (Annex D), from the
specification's archive 29328-h50.zip. Tests validate the Sh-Data the TAS writes against it
(with `xmllint`, when installed).

Local change: two type references in the published file start with a space
(`type=" tTADSinformationExtension2"` on line 1000, `type=" tPSUserState"` on line 1039), so
the schema does not compile. The spaces are removed; nothing else differs.
