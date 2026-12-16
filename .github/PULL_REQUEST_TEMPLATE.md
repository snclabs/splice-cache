## What and why

<!-- What this changes and the reason for it. Link the issue if there is one. -->

## How it was checked

<!-- Commands you ran and what they showed. State what was not tested. -->

- [ ] `go vet ./...` and `go test ./...` pass
- [ ] `gofmt -l .` prints nothing
- [ ] `scripts/smoke.sh` passes (or `deploy/windows/Smoke.ps1` on Windows)

## Compatibility

- [ ] No third-party Go module was added (`go.mod` has no `require`)
- [ ] No change to a contract version, or the change follows `docs/operations/versioning.md`:
      HTTP API `v1`, configuration `version: 1`, data schema and key prefix `sc:v1`, plan contract
- [ ] User-visible changes are listed under `## [Unreleased]` in `CHANGELOG.md`
- [ ] Documentation and deployment files were updated where behaviour changed
