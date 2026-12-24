# Third-party notices

SonKoz Glide's own source code is released under the [MIT License](LICENSE).
The application bundles or links the third-party components listed below. Each
remains under its own license; the full license texts are in [`licenses/`](licenses).

## Bundled binaries (`resources/`)

The driver for the target architecture is embedded into `SonKozGlide.exe` and
extracted to `%ProgramData%\SonKozGlide` at runtime. It is distributed
unmodified, with its original signature.

| File | Component | License | Upstream |
|---|---|---|---|
| `WinDivert64.sys` (x64), `WinDivert32.sys` (x86) | WinDivert 2.2.2 — Copyright © Basil 2011-2022 | LGPL-3.0 or GPL-2.0 — [`licenses/WinDivert-LICENSE.txt`](licenses/WinDivert-LICENSE.txt) | https://github.com/basil00/WinDivert |

Corresponding source for WinDivert 2.2.2 is available at
https://github.com/basil00/WinDivert/tree/v2.2.2.

SHA-256 of the bundled files:

```
8da085332782708d8767bcace5327a6ec7283c17cfb85e40b03cd2323a90ddc2  x64/WinDivert64.sys
2f43f4251be4d72dd56c91bf6cce475d379eb9ba6c4dda2be3022ea633d5e807  x86/WinDivert32.sys
```

## Packet engine

The packet engine in [`internal/desync`](internal/desync) reimplements, in Go,
the desync methods of **zapret** (https://github.com/bol-van/zapret), Copyright
(c) 2016-2024 bol-van, licensed MIT —
[`licenses/zapret-MIT.txt`](licenses/zapret-MIT.txt).
[`internal/divert`](internal/divert) talks to the WinDivert driver through its
documented device interface and does not use the WinDivert library.

## Frontend assets (installed with npm)

| Package | License |
|---|---|
| `@fontsource/figtree` — Figtree, Copyright 2022 The Figtree Project Authors | SIL Open Font License 1.1 |
| `@fortawesome/fontawesome-free` 6 — Font Awesome Free by Fonticons, Inc. | Icons: CC BY 4.0, fonts: SIL OFL 1.1, code: MIT |
| `vite` (build only) | MIT |

## Go modules compiled into the executable

| Module | License |
|---|---|
| `github.com/wailsapp/wails/v2` | MIT |
| `github.com/getlantern/systray` | Apache-2.0 |
| `github.com/creativeprojects/go-selfupdate` | MIT |
| `golang.org/x/sys`, `golang.org/x/net` | BSD-3-Clause |
| `gopkg.in/yaml.v3` | MIT and Apache-2.0 |

Indirect dependencies are listed in [`go.mod`](go.mod); their license files ship
with each module in the Go module cache.

## Android client (`android/`)

The Android application links the following at build time.

| Component | License |
|---|---|
| `gvisor.dev/gvisor` (userspace network stack) | Apache-2.0 |
| `golang.org/x/net`, `golang.org/x/sys`, `golang.org/x/mobile` | BSD-3-Clause |
| `github.com/google/btree`, `golang.org/x/exp`, `golang.org/x/time` | Apache-2.0 / BSD-3-Clause |
| AndroidX, Jetpack Compose, Material 3 | Apache-2.0 |
| Kotlin standard library | Apache-2.0 |

The low-TTL fake and ClientHello split logic in
[`android/core/glide/desync.go`](android/core/glide/desync.go) reimplements, in Go,
the unprivileged desync approach of **byedpi** (https://github.com/hufrea/byedpi),
which is licensed MIT. No byedpi source is copied.
