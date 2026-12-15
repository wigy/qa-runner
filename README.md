# QA Runner

See VISION.md for the overview.

## Testing

```
go test ./...
```

CI runs `go vet ./...` and `go test -race ./...`.
