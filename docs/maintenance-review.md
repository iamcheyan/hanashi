# Maintenance Review

## Implemented

- Plugin registry mutations use a shared per-root mutex and an OS file lock. Separate managers and separate installer processes cannot overwrite each other's registry entries.
- Web conversation organization lives in `internal/webchat/organization.go`. Reads return detached snapshots, failed persistence does not commit in-memory changes, and HTTP handlers report persistence errors.
- Tool permissions are explicit: `chat`, `readonly` (default), and `full`. Full access is not a sandbox. Write, edit, and shell are only advertised and dispatched in full mode.
- Mutating tool calls run in model order. Failed tools retain diagnostic output; shell failures and cancellation return errors.
- Detached web service control verifies process identity before signaling. Missing service state is harmless. Windows uses process termination rather than unsupported interrupt signaling.

## Verification

- `go test ./...`
- `go test -race ./...`
- `go vet ./...`
- Windows amd64 and macOS arm64 builds with CGO disabled.
- Complete packaging of eight plugin ZIPs from pinned upstream archives, followed by install-disabled, enable, disable, remove, and list for all three plugins via the built CLI in isolated state. The Linux XERJ entry reports `xerj v1.0.0-rc.105`.
- Real-browser smoke test: page initialization and folder creation with isolated conversation state; isolated PTY smoke test observed the top notification area and harness menu.
- Regression tests cover independent installer processes, detached organization snapshots, concurrent organization access, failed saves, serial tool execution, retained diagnostics, and refusal to signal an unrelated process.

Cross-compilation does not replace execution on Windows or macOS. Browser smoke testing does not constitute full responsive or visual acceptance testing.

## Remaining Work

- Web chat is now a bundled default feature: the page is embedded in the binary and `/web` needs no plugin. Vim Browser still externalizes resources only; terminal browsing remains in the host. See `plugins.md` for the Vim/XERJ boundary.
- Validate plugin installation against actual GitHub release assets after publishing them. Offline lifecycle tests do not validate the production download path.
- Isolated PTY confirmed notification rendering and the harness menu; complete visual acceptance during resize, selection and Vim browsing remains.
- Project-scoped Pi session discovery handles nested sessions and preserves ordinary flat IDs; regression tests reject escaping paths and symlinks. Continue checking real nested sessions when available.
- Run detached-service lifecycle tests on Windows and macOS. Identity checks deliberately refuse to stop a process they cannot verify.
- Interactive plugin activation and `/web` now avoid persisting an enabled preference before starting the service. CLI enable/disable roll back registry changes on preference errors; removal reports clearly when cleanup of preferences fails. Repeat acceptance on a real terminal before release.

Existing issue worktrees remain intact. This review does not mark their issues closed or imply a release has been published.
