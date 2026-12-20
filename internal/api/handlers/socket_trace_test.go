package handlers

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/Silo-Server/silo-server/internal/auth"
	evt "github.com/Silo-Server/silo-server/internal/events"
)

// A socket's repeated authority checks leave the upgrade request's trace while
// keeping its values and ending with the socket.
func TestEventsSocketAuthorityChecksLeaveRequestTrace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		request := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{
			TraceID:    trace.TraceID{1},
			SpanID:     trace.SpanID{1},
			TraceFlags: trace.FlagsSampled,
		}))
		type checkValueKey struct{}
		request = context.WithValue(request, checkValueKey{}, "kept")
		ctx, cancel := context.WithCancel(request)
		defer cancel()
		h := &EventsSocketV2{checkInterval: time.Second}
		h.Validate = func(checkCtx context.Context, _ evt.SocketIdentity) (context.Context, *auth.Claims, error) {
			if sc := trace.SpanContextFromContext(checkCtx); sc.IsValid() {
				t.Errorf("socket check ran in request trace %s", sc.TraceID())
			}
			if got := checkCtx.Value(checkValueKey{}); got != "kept" {
				t.Errorf("socket check lost request value: %v", got)
			}
			cancel()
			return checkCtx, &auth.Claims{}, nil
		}
		if err := h.awaitAuthorityLoss(ctx, evt.SocketIdentity{}); err != nil {
			t.Fatalf("awaitAuthorityLoss = %v", err)
		}
	})
}
