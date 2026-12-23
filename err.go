package grpcerr

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mailstepcz/serr"
	"github.com/maypok86/otter/v2"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Convertible is an error convertible into a gRPC error.
type Convertible interface {
	error
	GRPCErrorCode() codes.Code
}

// ErrorCode is a machine-readable code of an error for the client, such as INVALID_FOREIGN_KEY.
type ErrorCode string

// ErrorCodeDomain is the Domain of the google.rpc.ErrorInfo detail that carries an [ErrorCode];
// ErrorCodeOf ignores an ErrorInfo of any other domain, such as one passed on from an outside API.
const ErrorCodeDomain = "mailstep.run"

// ErrorCoder is an error carrying an [ErrorCode]; Convert sends the code as the Reason of a google.rpc.ErrorInfo
// status detail. The method returns an [ErrorCode], not a string, so the ErrorCode() string of AWS SDK errors
// doesn't reach the client.
type ErrorCoder interface {
	error
	ErrorCode() ErrorCode
}

// ConvertibleError is an error convertible into a gRPC error.
type ConvertibleError struct {
	err  error
	code codes.Code
}

// New creates a new error convertible into a gRPC error.
func New(err string, code codes.Code, attrs ...serr.Attributed) ConvertibleError {
	return Wrap("", errors.New(err), code, attrs...)
}

// Wrap wraps an error into one convertible into a gRPC error.
func Wrap(msg string, err error, code codes.Code, attrs ...serr.Attributed) ConvertibleError {
	if len(attrs) > 0 {
		err = serr.Wrap(msg, err, attrs...)
	} else if msg != "" {
		err = fmt.Errorf("%s: %w", msg, err)
	}
	return ConvertibleError{
		err:  err,
		code: code,
	}
}

func (err ConvertibleError) Error() string {
	return err.err.Error()
}

func (err ConvertibleError) Unwrap() error {
	return err.err
}

// GRPCErrorCode is the corresponding gRPC error code.
func (err ConvertibleError) GRPCErrorCode() codes.Code {
	return err.code
}

var _ Convertible = ConvertibleError{}

var (
	codeCache = otter.Must(&otter.Options[error, codes.Code]{
		MaximumSize:      5_000,
		ExpiryCalculator: otter.ExpiryWriting[error, codes.Code](30 * time.Minute),
	})
)

// Convert converts the error into a gRPC error.
//
// If err (or anything in its chain) carries a serr.UserMessager user-friendly
// message, that message is used as the gRPC status message — the technical
// chain stays available via the returned error's OriginalError() for logging
// and Sentry. Without a user message, the message is err.Error() — identical
// to legacy behavior. Invalid UTF-8 in the message becomes U+FFFD. The first
// ErrorCoder in the chain adds its code as a google.rpc.ErrorInfo detail, read
// back with ErrorCodeOf; a code received in a gRPC status from another service
// is not passed on.
func Convert(err error) error {
	msg := serr.ExtractUserMessage(err)
	if len(msg) == 0 {
		msg = err.Error()
	}
	// a status with details travels as a marshalled proto, which rejects invalid UTF-8 and would drop the details;
	// every message gets it, so the message reads the same with or without a code
	msg = strings.ToValidUTF8(msg, "\uFFFD")

	st := status.New(statusCode(err), msg)
	if coder, ok := errors.AsType[ErrorCoder](err); ok && coder.ErrorCode() != "" {
		// WithDetails fails only on codes.OK or a detail that doesn't marshal; the status without the code still holds
		if withCode, detailsErr := st.WithDetails(&errdetails.ErrorInfo{Reason: string(coder.ErrorCode()), Domain: ErrorCodeDomain}); detailsErr == nil {
			st = withCode
		}
	}

	return &convertedError{grpcErr: st.Err(), original: err}
}

// ErrorCodeOf returns the [ErrorCode] of err: the non-empty code of the first [ErrorCoder] in its chain, else the Reason of
// the google.rpc.ErrorInfo detail with [ErrorCodeDomain] of a gRPC status in its chain (an error received from
// another service), else "".
func ErrorCodeOf(err error) ErrorCode {
	if coder, ok := errors.AsType[ErrorCoder](err); ok && coder.ErrorCode() != "" {
		return coder.ErrorCode()
	}

	st, ok := status.FromError(err)
	if !ok {
		return ""
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetDomain() == ErrorCodeDomain {
			return ErrorCode(info.GetReason())
		}
	}
	return ""
}

// OriginalErrorer is implemented by errors returned from Convert. It exposes
// the original rich error chain.
type OriginalErrorer interface {
	OriginalError() error
}

// Original returns err's original error chain if err (or anything in its chain)
// implements OriginalErrorer; otherwise it returns err unchanged.
func Original(err error) error {
	var oe OriginalErrorer
	if errors.As(err, &oe) {
		return oe.OriginalError()
	}
	return err
}

// convertedError is returned by Convert. Its GRPCStatus() drives wire serialization
// (gRPC server framework prefers it over Error()), so the status message that
// reaches the client is the sanitized user message. Unwrap() returns the original
// rich error chain so errors.Is/As work, and OriginalError() exposes it explicitly
// for interceptors that want to log the technical chain instead of the user message.
type convertedError struct {
	grpcErr  error
	original error
}

func (e *convertedError) Error() string              { return e.grpcErr.Error() }
func (e *convertedError) Unwrap() error              { return e.original }
func (e *convertedError) GRPCStatus() *status.Status { s, _ := status.FromError(e.grpcErr); return s }

// OriginalError returns the original (rich) error passed to Convert, with its
// full chain preserved - for use in logging and observability.
func (e *convertedError) OriginalError() error { return e.original }

func statusCode(err error) codes.Code {
	if c, ok := getGRPCCode(err); ok {
		return c
	}

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return codes.NotFound
	case serr.IsCanceled(err):
		return codes.Canceled
	}

	return codes.Internal
}

func getGRPCCode(err error) (codes.Code, bool) {
	if c, ok := codeCache.GetIfPresent(err); ok {
		return c, true
	}

	if err, ok := err.(Convertible); ok {
		return err.GRPCErrorCode(), true
	}

	if err, ok := err.(wrappedErr); ok {
		return getGRPCCode(err.Unwrap())
	}

	if err, ok := err.(wrappedErrs); ok {
		errs := err.Unwrap()
		codes := make(map[codes.Code]struct{}, len(errs))
		for _, err := range errs {
			if c, ok := getGRPCCode(err); ok {
				codes[c] = struct{}{}
			}
		}
		if len(codes) > 1 {
			panic("more wrapped errors provide a gRPC code") // what should we do here?
		}
		if len(codes) == 0 {
			return 0, false
		}
		for c := range codes {
			// set value for future calls
			codeCache.Set(err, c)
			return c, true
		}
	}

	return 0, false
}

type wrappedErr interface {
	error
	Unwrap() error
}

type wrappedErrs interface {
	error
	Unwrap() []error
}

var _ OriginalErrorer = new(convertedError)
