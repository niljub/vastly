# Contributing

Keep vastly small: one Go binary, official Vast/HF HTTP APIs, no extra runtimes.

## Adding a connector

Connectors are thin launch wrappers. They must not edit client config files.

1. Add a command in `internal/cli` (see `goose`).
2. Read the endpoint from `.env` or `~/.config/vastly/state.json`.
3. Start the client with environment variables only (`OPENAI_BASE_URL`, `OPENAI_API_KEY`, `MODEL`, plus any client-specific names).
4. Document the command in the README.

`vastly up` keeps the SSH tunnel in the foreground. Run the connector in another terminal while `up` is still running.

## Local verification

```bash
go vet ./...
go test -race ./...
GOOS=windows GOARCH=amd64 go build ./cmd/vastly
GOOS=windows GOARCH=amd64 go vet ./...
GOOS=windows GOARCH=arm64 go build ./cmd/vastly
GOOS=windows GOARCH=arm64 go vet ./...
```
