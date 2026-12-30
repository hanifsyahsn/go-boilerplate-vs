# 0043 — Mocks from go.uber.org/mock, mockgen pinned as a go.mod tool

Status: built (2026-12-31) — every mock regenerated with `go.uber.org/mock/mockgen` v0.6.0, tests import
`go.uber.org/mock/gomock`, `github.com/golang/mock` is gone from `go.mod`.

## Decision
1. **`go.uber.org/mock` replaces `github.com/golang/mock`.** golang/mock was archived by its owners in 2023 (last
   release v1.6.0, 2021) and points to the uber fork, which is maintained, follows new Go releases (generics, new
   syntax) and keeps the same API (`gomock.NewController`, `EXPECT()`, `gomock.Any`, `InOrder`).
2. **mockgen is a tool in `go.mod`** (`tool go.uber.org/mock/mockgen`, Go 1.24's tool directive): `make mock` runs
   `go tool mockgen`, so the generator is always the version of the `gomock` library the tests import, on every
   machine and in CI, and nobody installs a `mockgen` — a different one on PATH can't regenerate a mock that no
   longer compiles. A bump is one `go get -tool go.uber.org/mock/mockgen@vX go.uber.org/mock@vX` and a regeneration.
3. **Every committed mock is regenerated** in the same change (the uber generator writes a slightly different file:
   an `isgomock` marker field, a header naming the command). Nothing else in a test changes but the import path.

## Why
An archived dependency gets no fixes: a Go release that its parser doesn't understand would stop mock generation,
and the security scan can't be told a fix is coming. Pinning the generator next to the library removes the "which
mockgen did you run" class of diffs.

## Tests
No behaviour changes: the full suite (`make check`) runs every unit test against the regenerated mocks; a
mock that no longer matched its interface would fail to compile.

## Adopting it in a derivative
`go get -tool go.uber.org/mock/mockgen@v0.6.0 && go get go.uber.org/mock@v0.6.0`; replace
`github.com/golang/mock/gomock` with `go.uber.org/mock/gomock` in every test and test helper; regenerate every
`mock_*.go` from the `// Source:` line in its header (`go tool mockgen -source=<it> -destination=<file>
-package=<its package>`); `go mod tidy` (golang/mock leaves `go.mod`); `make fmt` (the import moves within its
group); the Makefile's `mock` target calls `go tool mockgen`. Keep a `mockgen` binary on PATH only for repos not yet
moved. `make check`, then `make sec` (a dependency changed).
