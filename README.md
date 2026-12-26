# adb-pair

[Wireless ADB pairing](https://developer.android.com/tools/adb#connect-to-a-device-over-wi-fi) (Android 11+) from the command line.

![adb-pair pairing a phone (demo data)](docs/demo.gif)

## Install

Requires `adb` from Android SDK Platform-Tools 31 or newer.

Download and extract the archive for your platform from GitHub Releases, then move `adb-pair` somewhere on your `PATH`.

To build from source instead, run this from the repository root:

```sh
. bin/activate-hermit && go build -o adb-pair .
```

## QR code

```sh
./adb-pair            # same as: adb-pair qr
```

On the device: **Developer options > Wireless debugging > Pair device with QR code**.

- In iTerm2/WezTerm (tmux needs `set -g allow-passthrough on`) the QR is shown as an inline image.
- The PNG path is always printed on stdout as `QR_PNG=/path.png`. Use `--png out.png` to keep it at a fixed path
  (temp files are deleted on exit).
- `--display auto|image|text|none` overrides the terminal output.

### Agents / no visible terminal

```sh
./adb-pair --png /tmp/adb-pair.png
```

Show the PNG to the user. The command waits for the scan, then pairs and connects. stdout contains only
`KEY=value` lines (`QR_PNG=...`, `DEVICE=ip:port`); progress goes to stderr. Exit code is 0 on success, 1 on failure.

With the default `--display auto`, terminal output is suppressed when no visible terminal is detected
(non-TTY stdout, `TERM=dumb`, or an agent environment). Use `--display text` or `--display image` to force it.

## 6-digit pairing code (devices without a camera)

On the device: **Wireless debugging > Pair device with pairing code**.

```sh
./adb-pair code             # finds the device via mDNS, prompts for the code
./adb-pair code 123456      # non-interactive
./adb-pair code 123456 --target 192.168.1.20:37123   # skip discovery
```

## Flags

| Flag | Default | |
|---|---|---|
| `--timeout` | `2m` | How long to wait for the device |
| `--connect` | `true` | Run `adb connect` after pairing if the device didn't auto-connect |
| `--adb` | auto | Path to adb (`$ADB`, `$ANDROID_HOME`, `PATH`, `~/Library/Android/sdk`) |
