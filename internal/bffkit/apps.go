package bffkit

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/h2a26/go/internal/grpcx"
)

// AppClasses are the app BFFs' rate classes (BFF TSD §5.6).
func AppClasses() map[string]Class {
	return map[string]Class{
		"otp":    {User: Limit{5, time.Hour}, Device: Limit{10, time.Hour}, IP: Limit{30, time.Hour}},
		"quotes": {User: Limit{60, time.Minute}, Device: Limit{60, time.Minute}, IP: Limit{600, time.Minute}},
		"book":   {User: Limit{10, time.Minute}, Device: Limit{10, time.Minute}, IP: Limit{100, time.Minute}},
		// Search as you type (maps TSD §5.7): 10 a second.
		"places": {User: Limit{600, time.Minute}, Device: Limit{600, time.Minute}, IP: Limit{6000, time.Minute}},
		// At the start, after a wrong turn and for the next leg (trip TSD §5.7).
		"navigation": {User: Limit{20, time.Minute}, Device: Limit{20, time.Minute}, IP: Limit{600, time.Minute}},
		"default":    {User: Limit{120, time.Minute}, IP: Limit{1200, time.Minute}},
		// The public share page refreshes every 5 s (trust-safety TSD §5.2): a few viewers per IP.
		"share": {IP: Limit{120, time.Minute}},
	}
}

// PhoneRateKey keys OTP limits by the phone number in the body (hashed before it is used).
func PhoneRateKey(body []byte) string {
	var b struct {
		Phone string `json:"phone"`
	}
	if json.Unmarshal(body, &b) != nil {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, b.Phone)
}

// Errors turns gRPC errors into apperr errors that keep the callee's ErrorInfo, so
// handlers return them as they are and ProblemFrom maps them.
func Errors() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		return grpcx.FromStatus(invoker(ctx, method, req, reply, cc, opts...))
	}
}

// Dial connects to a domain service with identity forwarding and error mapping.
func Dial(target string) (*grpc.ClientConn, error) {
	return grpcx.Dial(target, grpcx.ClientOptions{Interceptors: []grpc.UnaryClientInterceptor{Forward(), Errors()}})
}
