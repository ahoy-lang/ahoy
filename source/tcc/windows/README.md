# Windows TCC (debug backend)

These files are the official **Tiny C Compiler 0.9.27 win32 binary** package
(`tcc-0.9.27-win32-bin.zip`) from the TinyCC release archive
(<https://download.savannah.gnu.org/releases/tinycc/>). They are shipped so
`ahoy -r` has the same fast debug backend on Windows as on Linux.

- `tcc.exe` — PE32 compiler for 32-bit Windows targets, selected when
  `GOARCH=386`.
- `x86_64-win32-tcc.exe` — PE32 host executable that targets x86-64 (it runs
  under WoW64 on 64-bit Windows), preferred on amd64 Windows so generated
  programs match the host architecture.
- `libtcc.dll` — libtcc runtime (kept for completeness; not needed by the
  standalone compiler).
- `lib/libtcc1-32.a`, `lib/libtcc1-64.a` — TCC runtime libraries; the compiler
  picks the matching one when linking.
- `include/`, `lib/*.def` — the vendored headers and import definitions used
  by generated Ahoy programs.

TCC is distributed under the LGPL; see `../LICENSE`. Binaries are embedded
into `ahoy-bin` with `//go:embed tcc` and extracted to the user cache on
first use (`source/embedded_tcc.go`). No build-time download is required.
