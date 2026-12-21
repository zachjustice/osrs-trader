## Summary

<!-- What changes, and the motive in plain, flat language using simple example(s) if necessary. -->

Closes [issue](https://github.com/zachjustice/quality-flipping-algorithm/issues/NN)

## Verification

<!-- Which checks you ran, and anything CI cannot see: a command's output
before and after, a screenshot of web UI, a backtest comparison. -->

- [ ] `gofmt -l .`, `go vet ./...`, `go test ./internal/... ./cmd/...`
- [ ] e2e suite against a fresh `bin/flip`
- [ ] `cd web && npm ci && npm run check && npm run test:browser` (web changes; install Chromium, Firefox and WebKit first)
