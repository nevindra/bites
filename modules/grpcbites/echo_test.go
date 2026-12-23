package grpcbites_test

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The test service, written by hand as protoc-gen-go-grpc would write it: test.Echo has a unary
// method Echo and a server-streaming method Count, on the well-known StringValue message, so the
// tests need no generated code of their own.

type EchoServer interface {
	Echo(context.Context, *wrapperspb.StringValue) (*wrapperspb.StringValue, error)
	Count(*wrapperspb.StringValue, grpc.ServerStreamingServer[wrapperspb.StringValue]) error
}

var echoDesc = grpc.ServiceDesc{
	ServiceName: "test.Echo",
	HandlerType: (*EchoServer)(nil),
	Methods:     []grpc.MethodDesc{{MethodName: "Echo", Handler: echoHandler}},
	Streams:     []grpc.StreamDesc{{StreamName: "Count", Handler: countHandler, ServerStreams: true}},
}

func echoHandler(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
	in := new(wrapperspb.StringValue)
	if err := dec(in); err != nil {
		return nil, err
	}
	if interceptor == nil {
		return srv.(EchoServer).Echo(ctx, in)
	}
	info := &grpc.UnaryServerInfo{Server: srv, FullMethod: "/test.Echo/Echo"}
	return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
		return srv.(EchoServer).Echo(ctx, req.(*wrapperspb.StringValue))
	})
}

func countHandler(srv any, stream grpc.ServerStream) error {
	in := new(wrapperspb.StringValue)
	if err := stream.RecvMsg(in); err != nil {
		return err
	}
	return srv.(EchoServer).Count(in, &grpc.GenericServerStream[wrapperspb.StringValue, wrapperspb.StringValue]{ServerStream: stream})
}

// echoClient calls test.Echo on conn.
type echoClient struct{ cc grpc.ClientConnInterface }

func (c echoClient) Echo(ctx context.Context, s string) (string, error) {
	out := new(wrapperspb.StringValue)
	err := c.cc.Invoke(ctx, "/test.Echo/Echo", wrapperspb.String(s), out)
	return out.GetValue(), err
}

func (c echoClient) Count(ctx context.Context, s string) ([]string, error) {
	st, err := c.cc.NewStream(ctx, &echoDesc.Streams[0], "/test.Echo/Count")
	if err != nil {
		return nil, err
	}
	if err := st.SendMsg(wrapperspb.String(s)); err != nil {
		return nil, err
	}
	if err := st.CloseSend(); err != nil {
		return nil, err
	}
	var got []string
	for {
		out := new(wrapperspb.StringValue)
		if err := st.RecvMsg(out); err != nil {
			return got, ignoreEOF(err)
		}
		got = append(got, out.GetValue())
	}
}

// streams is the test.Streams service: Follow sends one message and then waits, for the context or
// for release; Talk echoes what it is sent until the client closes.
type StreamsServer interface {
	Follow(*wrapperspb.StringValue, grpc.ServerStreamingServer[wrapperspb.StringValue]) error
	Talk(grpc.BidiStreamingServer[wrapperspb.StringValue, wrapperspb.StringValue]) error
}

var streamsDesc = grpc.ServiceDesc{
	ServiceName: "test.Streams",
	HandlerType: (*StreamsServer)(nil),
	Streams: []grpc.StreamDesc{
		{StreamName: "Follow", Handler: followHandler, ServerStreams: true},
		{StreamName: "Talk", Handler: talkHandler, ServerStreams: true, ClientStreams: true},
	},
}

func followHandler(srv any, stream grpc.ServerStream) error {
	in := new(wrapperspb.StringValue)
	if err := stream.RecvMsg(in); err != nil {
		return err
	}
	return srv.(StreamsServer).Follow(in, &grpc.GenericServerStream[wrapperspb.StringValue, wrapperspb.StringValue]{ServerStream: stream})
}

func talkHandler(srv any, stream grpc.ServerStream) error {
	return srv.(StreamsServer).Talk(&grpc.GenericServerStream[wrapperspb.StringValue, wrapperspb.StringValue]{ServerStream: stream})
}

// stream opens method of test.Streams on cc, sends s and returns the stream once one message has
// come back, so that the handler is running.
func openStream(ctx context.Context, cc grpc.ClientConnInterface, method, s string) (grpc.ClientStream, error) {
	desc := &streamsDesc.Streams[0]
	if method == "Talk" {
		desc = &streamsDesc.Streams[1]
	}
	st, err := cc.NewStream(ctx, desc, "/test.Streams/"+method)
	if err != nil {
		return nil, err
	}
	if err := st.SendMsg(wrapperspb.String(s)); err != nil {
		return nil, err
	}
	if method == "Follow" {
		if err := st.CloseSend(); err != nil {
			return nil, err
		}
	}
	return st, st.RecvMsg(new(wrapperspb.StringValue))
}
