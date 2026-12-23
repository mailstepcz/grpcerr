package grpcerr

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/mailstepcz/serr"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	spb "google.golang.org/genproto/googleapis/rpc/status"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const (
	invalidForeignKeyCode ErrorCode = "INVALID_FOREIGN_KEY"
	// codedErrorText differs from the code, so a test tells the message from the code.
	codedErrorText = "referenced entity does not exist"
)

func TestConvert(t *testing.T) {
	req := require.New(t)

	dummyErr := Wrap("", errors.ErrUnsupported, codes.Unimplemented)

	req.Equal(codes.Unimplemented, status.Code(Convert(dummyErr)))

	req.Equal("unsupported operation", dummyErr.Error())

	req.True(errors.Is(dummyErr, errors.ErrUnsupported))

	req.Equal(codes.NotFound, status.Code(Convert(sql.ErrNoRows)))

	req.Equal(codes.Canceled.String(), status.Code(Convert(context.Canceled)).String())
}

func TestConvertWrappedError(t *testing.T) {
	req := require.New(t)

	dummyErr := serr.Wrap("wrapped", Wrap("", errors.ErrUnsupported, codes.Unimplemented))

	req.Equal(codes.Unimplemented, status.Code(Convert(dummyErr)))

	req.Equal("wrapped: unsupported operation", dummyErr.Error())

	req.True(errors.Is(dummyErr, errors.ErrUnsupported))

	req.Equal(codes.NotFound, status.Code(Convert(serr.Wrap("wrapped", sql.ErrNoRows))))
}

func TestConvertWrappedErrors(t *testing.T) {
	req := require.New(t)

	dummyErr := errors.Join(errors.New("some error"), Wrap("", errors.ErrUnsupported, codes.Unimplemented))

	req.Equal(codes.Unimplemented, status.Code(Convert(dummyErr)))

	req.Equal("some error\nunsupported operation", dummyErr.Error())

	req.True(errors.Is(dummyErr, errors.ErrUnsupported))

	req.Equal(codes.NotFound, status.Code(Convert(errors.Join(errors.New("some error"), sql.ErrNoRows))))
}

func TestConvertWithUserMessage(t *testing.T) {
	t.Run("user message becomes gRPC status message", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Do not press that button!",
		)
		convertedErr := Convert(domainErr)

		s, ok := status.FromError(convertedErr)
		req.True(ok)
		req.Equal(codes.NotFound, s.Code())
		req.Equal("Do not press that button!", s.Message())
	})

	t.Run("backward compat — no user message uses err.Error()", func(t *testing.T) {
		req := require.New(t)

		domainErr := Wrap("", errors.New("getting entity"), codes.NotFound)
		convertedErr := Convert(domainErr)

		s, ok := status.FromError(convertedErr)
		req.True(ok)
		req.Equal(codes.NotFound, s.Code())
		req.Equal("getting entity", s.Message())
	})

	t.Run("errors.Is traverses convertedError into rich chain", func(t *testing.T) {
		req := require.New(t)

		sentinelErr := errors.New("getting entity")
		domainErr := serr.WithUserMessage(
			Wrap("", sentinelErr, codes.NotFound),
			"Do not press that button!",
		)
		convertedErr := Convert(domainErr)

		req.True(errors.Is(convertedErr, sentinelErr))
	})

	t.Run("OriginalError exposes the rich chain", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Do not press that button!",
		)
		convertedErr := Convert(domainErr)

		oe, ok := convertedErr.(OriginalErrorer)
		req.True(ok)
		req.Equal(domainErr, oe.OriginalError())
		req.Contains(oe.OriginalError().Error(), "getting entity")
	})

	t.Run("ExtractUserMessage on converted error works through Unwrap chain", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Do not press that button!",
		)
		convertedErr := Convert(domainErr)
		req.Equal("Do not press that button!", serr.ExtractUserMessage(convertedErr))
	})

	t.Run("user message survives through serr.Wrap layer", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Getting order.",
		)
		serviceErr := serr.Wrap("tx failed", domainErr, serr.String("id", uuid.New().String()))
		convertedErr := Convert(serviceErr)

		s, ok := status.FromError(convertedErr)
		req.True(ok)
		req.Equal(codes.NotFound, s.Code())
		req.Equal("Getting order.", s.Message())
	})
}

func TestOriginal(t *testing.T) {
	t.Run("converted error returns its rich chain", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Entity was not found, please check ID.",
		)
		convertedErr := Convert(domainErr)

		req.Equal("rpc error: code = NotFound desc = Entity was not found, please check ID.", convertedErr.Error())
		req.Equal(domainErr, Original(convertedErr)) // should be 'getting entity'
	})

	t.Run("converted error returns its rich chain w/o user message", func(t *testing.T) {
		req := require.New(t)

		domainErr := Wrap("", errors.New("getting entity"), codes.NotFound)
		convertedErr := Convert(domainErr)

		req.Equal("rpc error: code = NotFound desc = getting entity", convertedErr.Error())
		req.Equal(domainErr, Original(convertedErr))
	})

	t.Run("plain error is returned unchanged", func(t *testing.T) {
		req := require.New(t)

		rawErr := errors.New("plain")
		req.Same(rawErr, Original(rawErr))
	})

	t.Run("nil returns nil", func(t *testing.T) {
		require.NoError(t, Original(nil))
	})

	t.Run("wrapped converted error is unwrapped via errors.As", func(t *testing.T) {
		req := require.New(t)

		domainErr := serr.WithUserMessage(
			Wrap("", errors.New("getting entity"), codes.NotFound),
			"Entity was not found, please check ID.",
		)
		convertedErr := Convert(domainErr)
		// outerErr layers a serr.Wrap on top of convertedErr; Original must
		// still reach OriginalErrorer via errors.As.
		outerErr := serr.Wrap("outer", convertedErr)

		req.Equal(domainErr, Original(outerErr)) // should be 'getting entity'
	})
}

func TestConvertCanceled(t *testing.T) {
	t.Run("downstream gRPC Canceled no longer becomes Internal", func(t *testing.T) {
		req := require.New(t)

		// the production shape: a cancelled call to another service, wrapped by the
		// service layer and given a user message before reaching the handler
		serviceErr := serr.WithUserMessage(
			serr.Wrap("enriching ranked users with details",
				serr.Wrap("getting users details from user service",
					status.Error(codes.Canceled, "context canceled"))),
			"Unable to load productivity ranking.",
		)

		s, ok := status.FromError(Convert(serviceErr))
		req.True(ok)
		req.Equal(codes.Canceled, s.Code())
		req.Equal("Unable to load productivity ranking.", s.Message())
	})

	t.Run("an explicitly tagged code still wins over a cancelled cause", func(t *testing.T) {
		req := require.New(t)

		domainErr := Wrap("", status.Error(codes.Canceled, "context canceled"), codes.Internal)

		req.Equal(codes.Internal, status.Code(Convert(domainErr)))
	})

	t.Run("an unrelated failure still maps to codes.Internal", func(t *testing.T) {
		req := require.New(t)

		req.Equal(codes.Internal, status.Code(Convert(serr.Wrap("listing timelogs", errors.New("boom")))))
	})
}

func TestConvertSendsErrorCodeOverTheWire(t *testing.T) {
	cases := []struct {
		name        string
		err         error
		wantMessage string
	}{
		{
			name:        "error without a user message",
			err:         serr.Wrap("inserting", codedError{code: invalidForeignKeyCode}, serr.String("field", "parcelId")),
			wantMessage: "inserting: " + codedErrorText + " field=parcelId",
		},
		{
			name:        "user message with invalid UTF-8",
			err:         serr.WithUserMessage(codedError{code: invalidForeignKeyCode}, "barcode P\xffG is invalid"),
			wantMessage: "barcode P\uFFFDG is invalid",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := require.New(t)

			received := sendOverTheWire(t, Convert(tc.err))

			req.Equal(codes.InvalidArgument, status.Code(received))
			req.Equal(tc.wantMessage, status.Convert(received).Message())
			req.Equal(invalidForeignKeyCode, ErrorCodeOf(received))
			req.Equal(invalidForeignKeyCode, ErrorCodeOf(serr.Wrap("calling service", received)))
		})
	}
}

func TestErrorCodeOfReadsTheErrorItself(t *testing.T) {
	req := require.New(t)

	req.Equal(invalidForeignKeyCode, ErrorCodeOf(serr.Wrap("inserting", codedError{code: invalidForeignKeyCode})))
}

func TestErrorCodeOfIgnoresErrorInfoOfAnotherDomain(t *testing.T) {
	req := require.New(t)

	st, err := status.New(codes.PermissionDenied, "Try again").WithDetails(&errdetails.ErrorInfo{Reason: "SERVICE_DISABLED", Domain: "googleapis.com"})
	req.NoError(err)

	req.Empty(ErrorCodeOf(sendOverTheWire(t, st.Err())))
}

func TestConvertWithoutErrorCodeSendsNoDetails(t *testing.T) {
	req := require.New(t)

	received := sendOverTheWire(t, Convert(awsLikeError{code: "AccessDenied"}))

	req.Empty(status.Convert(received).Details())
	req.Empty(ErrorCodeOf(received))
}

func TestConvertWithAnEmptyErrorCodeSendsNoDetails(t *testing.T) {
	req := require.New(t)

	received := sendOverTheWire(t, Convert(codedError{code: ""}))

	req.Empty(status.Convert(received).Details())
}

func TestErrorCodeOfSkipsAnEmptyErrorCode(t *testing.T) {
	req := require.New(t)

	received := sendOverTheWire(t, Convert(codedError{code: invalidForeignKeyCode}))

	req.Equal(invalidForeignKeyCode, ErrorCodeOf(errors.Join(codedError{code: ""}, received)))
}

// sendOverTheWire marshals the status of err like the gRPC transport does for a status with details and returns what
// the client gets.
func sendOverTheWire(t *testing.T, err error) error {
	t.Helper()

	b, marshalErr := proto.Marshal(status.Convert(err).Proto())
	require.NoError(t, marshalErr)
	received := new(spb.Status)
	require.NoError(t, proto.Unmarshal(b, received))
	return status.FromProto(received).Err()
}

type codedError struct {
	code ErrorCode
}

func (e codedError) Error() string             { return codedErrorText }
func (e codedError) ErrorCode() ErrorCode      { return e.code }
func (e codedError) GRPCErrorCode() codes.Code { return codes.InvalidArgument }

// awsLikeError has the ErrorCode method of the AWS SDK errors, which must not leak to the client.
type awsLikeError struct {
	code string
}

func (e awsLikeError) Error() string     { return "api error " + e.code + ": request refused" }
func (e awsLikeError) ErrorCode() string { return e.code }
