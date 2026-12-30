# VTS Bill Sender

A Windows program that reads the VTS shop database (read-only) and emails or texts bills when they are printed,
held or changed. Settings and passwords are typed on each PC and stay there, encrypted by Windows.
**Never put a password, a key or a database file in this repository. It is public.**

## Send an update to every shop PC

1. Change the code.
2. Put a higher number in the file `VERSION`, for example `1.1.0` → `1.1.1`.
3. Push to `main`.

GitHub then tests the program on Windows, signs it and makes a release. Each PC installs it within about an hour
(or at once with **Update now** on its page). A change without a new number in `VERSION` is tested, but not sent.
If a test fails, nothing is released. If a new version does not work on a PC, that PC goes back to the previous one.

To take back a bad version, undo the change and release it with a **higher** number. Lower numbers are ignored.

## Install a new PC

Download `VTSBillSender.exe` from the latest release and open it. It keeps itself in `%LOCALAPPDATA%\VTSBillSender`.

## Signing key

The secret `SIGNING_KEY` (Settings → Secrets and variables → Actions) signs each release. The matching public key is
in `update.go`. Keep a copy of the private key in a safe place: without it, the PCs accept no more updates.

## Build by hand

`go build -ldflags "-H windowsgui -X main.version=1.1.0" -o VTSBillSender.exe .` with `GOOS=windows`.
Set `VTS_DB`, `VTS_PASS` and `VTS_PLAIN` to run the tests against a real database too.
