# RP4 Configurator

Windows GUI tool for configuring and diagnosing Honeywell RP4f mobile label printers over USB.
Written in Go 1.24+ with a WebView2 UI (pure Go, no CGO).

## Contents

| Path | What it is |
|---|---|
| `RP4Configurator.exe` | Built Windows binary (v1.2.0) |
| `source/` | Go source, UI (`source/ui/index.html`) and build notes (`source/BUILD.txt`) |
| `probe/` | USB enumeration / Fingerprint probe tools and their logs used during development |

## Features

- Wi-Fi setup with a network picker (printer-side scan merged with a Windows Native Wi-Fi scan)
- IPv4 configuration with read-back verification and address-in-use check
- Print a configuration label from live printer data
- Battery health assessment (capacity, cycles, temperature, voltage)
- Diagnostics and quick fixes (calibrate media, set clock, restart, command-language mode, Wi-Fi reset)

## Build

See [`source/BUILD.txt`](source/BUILD.txt).
