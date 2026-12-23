# grpcerr

Go support for gRPC error codes. Lets domain errors carry a `codes.Code`, an
optional user-facing message and an optional machine-readable error code, then
converts them into proper gRPC status errors at the service boundary while
keeping the original error chain available for logging and observability.

## Install

```sh
go get github.com/mailstepcz/grpcerr
```

## Overview

- Tag errors with a gRPC status code via `New` / `Wrap`, or by implementing the
  `Convertible` interface.
- Call `Convert` once at the gRPC handler boundary to turn a domain error into a
  `*status.Status`-bearing error.
- The wire-level status message is the user-friendly message extracted via
  `serr.ExtractUserMessage` when present, otherwise `err.Error()`. Invalid
  UTF-8 in it becomes U+FFFD: a status with details travels as a marshalled
  proto, which rejects invalid UTF-8, and gRPC would drop the details.
- An error implementing `ErrorCoder` also sends its `ErrorCode`, which the
  client reads with `ErrorCodeOf`.
- The original (rich) error chain is preserved — `errors.Is`/`errors.As` keep
  working, and `Original` (or the `OriginalErrorer` interface) exposes it for
  logging.
- `sql.ErrNoRows` maps to `codes.NotFound` and `context.Canceled` maps to
  `codes.Canceled` automatically. Anything else without a code falls back to
  `codes.Internal`.

## Usage

### Tagging an error with a gRPC code

```go
import (
    "errors"

    "github.com/mailstepcz/grpcerr"
    "google.golang.org/grpc/codes"
)

var ErrEntityMissing = grpcerr.New("entity missing", codes.NotFound)

func loadEntity(id string) error {
    return grpcerr.Wrap("loading entity", ErrEntityMissing, codes.NotFound)
}
```

### Converting at the gRPC boundary

```go
func (s *Server) GetEntity(ctx context.Context, req *pb.GetEntityRequest) (*pb.Entity, error) {
    e, err := s.repo.Load(ctx, req.GetId())
    if err != nil {
        return nil, grpcerr.Convert(err)
    }
    return e, nil
}
```

### Attaching a user-friendly message

`Convert` integrates with [`serr`](https://github.com/mailstepcz/serr): if any
error in the chain carries a user message via `serr.WithUserMessage`, that
message becomes the gRPC status message sent to the client. The technical chain
remains accessible for logs.

```go
domain := serr.WithUserMessage(
    grpcerr.Wrap("", errFromRepo, codes.NotFound),
    "Order not found.",
)

// Client sees status code NotFound with message "Order not found."
// Logs/Sentry can still inspect the full chain via grpcerr.Original.
return nil, grpcerr.Convert(domain)
```

### Sending an error code to the client

An error implementing `ErrorCoder` gives the client a machine-readable
`ErrorCode` next to the message, such as `INVALID_FOREIGN_KEY`, so the client
tells errors apart without parsing the message.

- `Convert` sends the code of the first `ErrorCoder` in the chain as the
  `Reason` of a `google.rpc.ErrorInfo` status detail with the domain
  `ErrorCodeDomain`. An empty code sends no detail.
- `ErrorCodeOf` reads the code back: from an `ErrorCoder` in the chain, else
  from that detail of a gRPC status in the chain — an error received from
  another service. An `ErrorInfo` of another domain is ignored.
- A code received from another service is not passed on: `Convert` sends only
  the code of an `ErrorCoder`, so a service maps a received error to an error of
  its own to send a code.
- `ErrorCoder.ErrorCode` returns `ErrorCode`, not `string`, so the
  `ErrorCode() string` of AWS SDK errors doesn't reach the client.

```go
type invalidForeignKeyError struct{}

func (invalidForeignKeyError) Error() string                { return "referenced entity does not exist" }
func (invalidForeignKeyError) ErrorCode() grpcerr.ErrorCode { return "INVALID_FOREIGN_KEY" }
func (invalidForeignKeyError) GRPCErrorCode() codes.Code    { return codes.InvalidArgument }

// server side: status InvalidArgument with the code in an ErrorInfo detail
return nil, grpcerr.Convert(serr.Wrap("inserting action log", invalidForeignKeyError{}))

// client side
grpcerr.ErrorCodeOf(err) // "INVALID_FOREIGN_KEY"
```

### Accessing the original error in interceptors

```go
log.Error("rpc failed", "err", grpcerr.Original(err))
```

`Original` returns the rich pre-conversion chain when `err` (or anything in its
chain) implements `OriginalErrorer`; otherwise it returns `err` unchanged.

## API

- `New(msg string, code codes.Code, attrs ...serr.Attributed) ConvertibleError`
- `Wrap(msg string, err error, code codes.Code, attrs ...serr.Attributed) ConvertibleError`
- `Convert(err error) error` — produces an error whose `GRPCStatus()` carries
  the resolved code and message; `Unwrap()` returns the original chain.
  Invalid UTF-8 in the message becomes U+FFFD. Only the code of an
  `ErrorCoder` is sent, never one received from another service.
- `Convertible` — interface for any error that can report its own
  `GRPCErrorCode()`. Wrapped errors (`Unwrap() error` and `Unwrap() []error`)
  are traversed automatically.
- `OriginalErrorer` — interface implemented by errors returned from `Convert`,
  exposing the original (pre-conversion) chain via `OriginalError() error`.
- `Original(err error) error` — returns `err`'s original chain if available,
  otherwise returns `err` unchanged.
- `ErrorCode` — a machine-readable code of an error for the client.
- `ErrorCoder` — interface for an error that carries an `ErrorCode` via
  `ErrorCode() ErrorCode`; `Convert` sends it as a `google.rpc.ErrorInfo`.
- `ErrorCodeOf(err error) ErrorCode` — the code of the first `ErrorCoder` in
  the chain, else the code of a gRPC status in the chain, `""` without one.
- `ErrorCodeDomain` — the `Domain` of the `google.rpc.ErrorInfo` that carries
  the code; `ErrorCodeOf` ignores an `ErrorInfo` of any other domain.

## Code resolution

`Convert` resolves the gRPC code in this order:

1. `Convertible.GRPCErrorCode()` on the error or anywhere in its `Unwrap`
   chain (single or joined).
2. `errors.Is(err, sql.ErrNoRows)` → `codes.NotFound`.
3. `serr.IsCanceled(err)` → `codes.Canceled`. This covers more than
   `errors.Is(err, context.Canceled)` does — most importantly a downstream gRPC
   status carrying `codes.Canceled`, which never unwraps to `context.Canceled`,
   and a Postgres statement cancelled at the client's request. See the `serr`
   README for the full list.
4. Fallback → `codes.Internal`.

Joined errors must not provide more than one distinct gRPC code; doing so
panics.
