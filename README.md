# RP4 Configurator

**Set up, fix and health-check a Honeywell RP4f mobile label printer from a Windows PC, over a plain USB cable. No network, web page or vendor toolkit needed.**

![Platform](https://img.shields.io/badge/platform-Windows%2010%20%7C%2011%20x64-0078D6)
![Language](https://img.shields.io/badge/Go-1.24%2B-00ADD8)
![UI](https://img.shields.io/badge/UI-WebView2-5C2D91)
![Version](https://img.shields.io/badge/version-1.5.0-brightgreen)
![Dependencies](https://img.shields.io/badge/CGO-none-lightgrey)
[![License: MIT](https://img.shields.io/badge/license-MIT-yellow)](LICENSE)

One self-contained `.exe`. Plug the printer in, open the app, and it finds the printer, talks to it in its native Fingerprint command language, and gives you a point-and-click interface for everything that normally takes a manual, a terminal session and a lot of guessing.

<p align="center">
  <img src="screenshots/02-wifi-setup.png" alt="RP4 Configurator Wi-Fi setup page" width="900">
</p>

> [!WARNING]
> **Tested, but not yet proven in production.** RP4 Configurator has been tested against a real Honeywell RP4f (203 dpi) over USB, but it has **not** been run in a production environment or across a fleet. Test it on a spare or non-critical printer first, and save a settings dump before changing anything.

---

## The problem

The Honeywell RP4f is a rugged belt-worn printer used for receipts, tickets and shelf labels. It's a good piece of hardware, but setting it up and keeping it running is painful:

| Pain point | What actually happens |
|---|---|
| **Wi‑Fi setup is chicken-and-egg** | The printer's configuration page is reached *over the network*, but the printer isn't on the network until it's configured. With no way in, you're left typing SSIDs and passphrases into the printer's tiny menus. |
| **The printer "goes silent"** | If the printer is set to Zebra (ZSim) or Datamax (DSim) emulation, it ignores Fingerprint commands entirely. To configuration software it looks dead, even though it prints fine. |
| **The connection breaks after sleep** | Every time the printer sleeps, restarts or is replugged, Windows gives it a **new USB device path**. Tools holding the old path silently stop working. |
| **Wi‑Fi failures give no reason** | When the printer won't join a network, nothing says why: radio off, wrong security type, out of range, no DHCP lease, or no route to the gateway all look the same. |
| **You can't copy a working setup** | The printer's settings tree **masks the stored Wi‑Fi password**, so you can't read it from a working printer to set up the next one. |
| **Battery health is guesswork** | The packs wear out, and a swollen or worn-out Li‑ion pack on someone's hip is a safety problem. The printer collects the data (cycle count, capacity, temperature, voltage) but never turns it into a verdict. |
| **The command channel is fragile** | Two programs reading the same USB pipe each get *half* of the printer's replies. A shell command that hangs can freeze the printer's command interpreter until a power cycle. |

## The solution

RP4 Configurator talks to the printer directly over the USB printer-class interface it already exposes, and works around each of these problems.

| Problem | How RP4 Configurator handles it |
|---|---|
| Chicken-and-egg Wi‑Fi setup | Configures Wi‑Fi and IP **over USB**, before the printer is on any network. Pick the network from a list, enter the password, click **Apply to printer**. |
| Silent printer / emulation mode | Detects the active command language (Fingerprint, Direct Protocol, Autosense, ZSim, DSim…). When Fingerprint is silent it probes ZPL (`~HI`) and DPL (`SOH A`) to name the emulation, and can switch the printer back to **Autosense**. |
| Lost connection after sleep | **Force connect** re-scans USB, tries the printer channel and the USB virtual COM port, clears stuck jobs and wins Autosense back, retrying for up to 2 minutes. |
| Unexplained Wi‑Fi failures | **Diagnostics** runs 17 pass/warn/fail checks across Connection, Printer, Wi‑Fi and Network, each with a plain-English explanation and a one-click fix where one exists. |
| Masked Wi‑Fi password | Reads the password the printer's Wi‑Fi system is actually using (where the `itadmin` account can read it) and saves complete **Wi‑Fi profiles** to a file, so the next printer takes one click. |
| Battery guesswork | Reads the smart-battery gauge and gives a **safety rating and a replace/retire verdict** against published thresholds (sources below). |
| Fragile channel | Allows only **one running copy** (closes leftover background copies) and runs every printer-side shell command under a **10-second kill watchdog**. |

---

## Screenshots

> Captured from the real app (v1.5.0) running on Windows 11. These were taken with **no printer attached**, so the printer panels are empty and Force connect is shown waiting for one. With an RP4f plugged in, the same panels fill with live data.

### Live status
The dashboard: live Wi‑Fi link, the saved Wi‑Fi profile, printer identity, battery, and every Wi‑Fi setting the printer reports. One click prints a configuration label or restarts the printer.

![Live status](screenshots/01-live-status.png)

### Force connect
When the printer won't answer (asleep, replugged, stuck in an emulation), **Force connect** keeps trying every route for up to 2 minutes and explains each step in plain English.

![Force connect running](screenshots/05-force-connect.png)

### Wi‑Fi setup
Join the printer to a network over USB: admin login, network picker (**Find networks**), band, power mode, security and password, plus **Save / Load profile** for setting up a fleet.

![Wi-Fi setup](screenshots/02-wifi-setup.png)

### IP address
DHCP or static. Mask and gateway are filled in from the PC's own networks (shown top right), and **Check if free** pings and ARPs the address before you assign it.

![IP address](screenshots/03-ip-address.png)

### Diagnostics
**Run diagnostics** runs the full check list in about 15–20 seconds. Change the printer's command mode, and use one-click quick fixes: calibrate media, set the clock, restart, reconnect USB, switch to Autosense, reset Wi‑Fi.

![Diagnostics](screenshots/04-diagnostics.png)

### Command console
Send raw Fingerprint commands and see the reply, with one-click presets for firmware, battery, settings dumps, `itadmin` login and health.

![Command console](screenshots/06-command-console.png)

### Activity log
Every action and printer reply, timestamped and saved to `%LOCALAPPDATA%\RP4Config\rp4config.log` with passwords masked.

![Activity log](screenshots/07-activity-log.png)

---

## Features

### Wi‑Fi setup
- **Network picker** that merges two scans: networks the *printer's own radio* can hear (`iw dev wlan0 scan dump`) and a Windows Native Wi‑Fi scan from the PC, which catches 5 GHz and out-of-range networks.
- Supports SSID, security type and pre-shared key.
- **Live Wi‑Fi connection** panel: link state, signal and IP, read live from the printer.
- **Show the password saved in the printer**: recovers the stored key. Some printers store the derived 64-digit hex key instead of the original words, and that key works exactly like the password on another printer.
- **Save / load Wi‑Fi profiles** (`rp4-wifi-profile` JSON) to set up a whole fleet the same way.
- **Reset Wi‑Fi to factory defaults** and **Wi‑Fi radio on/off**.

### IP address
- Static IPv4 or DHCP, written as a single update and **read back to verify** it took.
- **Auto-fills subnet mask and gateway** from the networks this PC is already on.
- **Address-in-use check** (ICMP ping + ARP) before assigning, so you don't collide with another device.

### Diagnostics and quick fixes

| Group | Checks |
|---|---|
| **Connection** | Printer answers over USB (with reply latency) |
| **Printer** | Printer status · Command language · Media setup · Printer clock · Sleep and auto-off timers · Battery |
| **Wi‑Fi** | Wi‑Fi module · Wi‑Fi radio · Wi‑Fi network configured · Printer can hear the network · Security matches the network · Joined the Wi‑Fi network |
| **Network** | Has an IP address · Static IP settings · Router (gateway) reachable · This PC can reach the printer over the network |

**One-click fixes:** Reconnect USB · Calibrate media · Set to labels with gaps · Set clock from this PC · Turn Wi‑Fi on · Set command language to Autosense · Restart printer (retry join).

### Battery health
Reads the SBS 1.1 smart-battery gauge (`/sys/class/power_supply/sbs-*`) plus Fingerprint's `BATTERY$` values, then rates the pack:

| Measure | Replace | Retire / unsafe | Source |
|---|---|---|---|
| Capacity vs. design | < 80 % | < 60 % | Battery University BU‑802; Samsung INR18650‑25R end-of-life spec (the pack's cells) |
| Charge cycles | > 500 (red band) | — | Honeywell RP2f/RP4f User Guide p.42: green 1–400, amber 400–500, red 500–999 |
| Charging temperature | outside 0–40 °C | < 0 °C or > 45 °C | RPf datasheet; Battery University BU‑410 |
| Operating temperature | outside −20–55 °C | > 60 °C | RPf datasheet; INR18650‑25R spec |
| Pack voltage (2S) | outside 5.0–8.4 V | > 8.5 V or < 3.0 V | Battery University BU‑808a |
| Physical damage | — | remove from service | OSHA SHIB 06‑20‑2019, NFPA |

### Everything else
- **Live status** header: model, firmware, command mode, battery, Wi‑Fi.
- **All settings** browser: read, change and dump any node of the printer's settings tree; save a dump to a file.
- **Print configuration label**: builds a configuration page from live printer data (system, media and printing, wireless, Bluetooth, serial) and prints it with Fingerprint commands. It doesn't use the printer's built-in label program, which can't run safely over the command channel.
- **Command mode** shown in the header and changeable from Diagnostics (with restart).
- **Command console** for sending raw Fingerprint statements, plus a full **Activity log**.

---

## How it works

```mermaid
flowchart LR
    subgraph PC["Windows PC"]
        UI["WebView2 UI<br/>(ui/index.html)"] <-->|JSON RPC| APP["Go backend<br/>(app.go)"]
        APP --> T["USB transport<br/>(transport.go)"]
        APP --> NET["Native Wi‑Fi scan,<br/>ICMP/ARP checks<br/>(wlan.go, netutil.go)"]
    end
    T <-->|"usbprint interface<br/>VID 0C2E · GUID 28d78fad-…"| P
    subgraph P["Honeywell RP4f"]
        FP["Fingerprint<br/>interpreter"] --> SH["Linux shell<br/>(iw, ip, /sys)"]
        FP --> SET["SETUP tree"]
    end
```

1. **Find the printer.** Enumerate the USB printer-class interface (`usbprint`, GUID `28d78fad-5a12-11d1-ae5b-0000f803a8c2`) of the Honeywell device (VID `0C2E`). The USB virtual COM port is the fallback.
2. **Open a reply channel.** Fingerprint has no built-in "reply to the host" over USB, so the app opens channel `#9` on `"usb1:"` and pins standard output to USB with `SETSTDIO 6`. Anything the printer prints to `#9` comes back on the USB IN pipe. On disconnect it restores auto-hunt with `SETSTDIO 100`.
3. **Read and write settings** with `SETUP "path,value"`, `SETUP GET "path",S$` and `SETUP WRITE "<section>","usb1:"`.
4. **Get live data** from the printer's Linux side: `RUN "su -p <pw> itadmin"`, then `RUN "iw dev wlan0 link"`, `ip addr`, `/sys/class/net/wlan0`, and so on, each under a 10-second watchdog.

### Force connect

```mermaid
flowchart TD
    A[Start: up to 120 s] --> B[Re-scan USB<br/>printer gets a new path after sleep/replug]
    B --> C[Open USB printer channel,<br/>then USB virtual COM port]
    C --> D[Clear anything stuck:<br/>half-sent job, running program]
    D --> E{Fingerprint answers?}
    E -- yes --> OK[Connected ✔]
    E -- no --> F[Nudge Autosense back to Fingerprint]
    F --> G{Answers now?}
    G -- yes --> OK
    G -- no --> H{Locked to ZSim / DSim?}
    H -- yes --> Z[Read Zebra status instead and stop:<br/>a locked emulation can't be forced over USB]
    H -- no --> I{Time left?}
    I -- yes --> B
    I -- no --> X[Give up and report each step]
```

---

## Getting started

### Requirements
- Windows 10 or 11, x64
- [Microsoft Edge WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/) (already on most Windows 10/11 PCs; the app tells you if it's missing)
- A Honeywell RP4f connected by USB

### Run
1. Plug the printer into the PC with USB and switch it on.
2. Run `RP4Configurator.exe`. No install needed.
3. Click **Connect**. If the printer doesn't answer, use **Force connect**.
4. Use the tabs: **Wi‑Fi setup**, **IP address**, **Diagnostics**, **Battery**, **All settings**.

The default printer admin account is `itadmin` / `pass` (Honeywell factory default). If you've changed it, use **Login itadmin**.

### Logs
`%LOCALAPPDATA%\RP4Config\rp4config.log`. Passwords are masked in the log.

---

## Building from source

Go 1.24+, no CGO. From `source/`:

```bat
go mod edit -dropreplace github.com/jchv/go-webview2 -dropreplace github.com/jchv/go-winloader -dropreplace golang.org/x/sys
go get github.com/jchv/go-webview2@latest golang.org/x/sys@v0.30.0
set GOOS=windows& set GOARCH=amd64& set CGO_ENABLED=0
go build -trimpath -ldflags "-s -w -H windowsgui" -o RP4Configurator.exe .
```

> `go.mod` points at local copies of `go-webview2`, `go-winloader` and `x/sys` (`../go-webview2` etc.), which aren't in this repo. The first two commands switch them to the published modules.

`rsrc_windows_amd64.syso` holds the icon, DPI-awareness manifest and version info, and is linked automatically.

---

## Repository layout

```
RP4Config/
├── RP4Configurator.exe        Built Windows binary
├── LICENSE                    MIT License
├── screenshots/               UI screenshots used in this README
├── source/
│   ├── main.go                Window, WebView2 host, RPC bridge
│   ├── app.go                 Connection state and every UI operation
│   ├── transport.go           USB printer-class / COM transport
│   ├── fingerprint.go         Fingerprint session (channel #9, SETUP, RUN)
│   ├── force.go               Force connect
│   ├── diag.go                Diagnostics checks and quick fixes
│   ├── battery_assess.go      Battery safety rating and thresholds
│   ├── wlan.go                Windows Native Wi‑Fi scan
│   ├── netutil.go             PC networks, subnet suggestions, ICMP/ARP checks
│   ├── psk.go                 Stored Wi‑Fi password recovery
│   ├── settings_write.go      Atomic settings writes
│   ├── single.go              Single-instance guard
│   ├── dpi.go, msgbox.go      DPI awareness, native message box
│   ├── ui/index.html          The entire UI (embedded into the .exe)
│   └── BUILD.txt              Build notes and changelog
└── probe/                     Development tools used to reverse-engineer the USB link
    ├── rp4probe.exe / rp4enum.exe
    └── probe.log / enum.log   Sample output
```

---

## Version history

| Version | Highlights |
|---|---|
| **1.5.0** (current) | Force connect, stored Wi‑Fi password recovery, Wi‑Fi profiles, expanded network diagnostics |
| **1.2.0** | Command-mode detection and switching, battery safety rating, IP page with read-back and in-use check, Diagnostics page with quick fixes |
| **1.1.0** | Merged printer + PC Wi‑Fi network picker, Print configuration label, single-instance guard, 10 s shell watchdog |

---

## License

Open source under the [MIT License](LICENSE): free to use, copy, modify and distribute, including commercially. Keep the copyright notice and license text with any copies.

## Disclaimer

**Testing status:** this software has been tested on a real Honeywell RP4f printer over USB, but it has **not been tested in a production environment**. Behavior on other firmware versions, other RP-series models, or in large deployments has not been verified. Use it at your own risk; see the [MIT License](LICENSE) "as is" terms.

Independent tool, not affiliated with or endorsed by Honeywell. "Honeywell", "Fingerprint" and "RP4f" are trademarks of their owners. Changing printer settings can take a printer off its network, so keep a settings dump (**All settings → Dump everything → Save to file**) before making changes in production.
