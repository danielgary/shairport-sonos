package sonos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"time"
)

// ActionError gives callers useful timing/stage context without printing URLs,
// tokens, request arguments, device response text, or wrapped network errors.
// Unwrap preserves errors.Is/As for deadline, cancellation, and SOAP handling.
type ActionError struct {
	Service, Action, Phase, Category string
	Elapsed                          time.Duration
	cause                            error
}

func (e *ActionError) Error() string {
	return fmt.Sprintf("Sonos %s.%s %s failed after %d ms (%s)", e.Service, e.Action, e.Phase, e.Elapsed.Milliseconds(), e.Category)
}
func (e *ActionError) Unwrap() error { return e.cause }

func errorCategory(e error) string {
	if e == nil {
		return "none"
	}
	if errors.Is(e, context.Canceled) {
		return "canceled"
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return "deadline"
	}
	var fault *SOAPError
	if errors.As(e, &fault) {
		return "soap"
	}
	var ne net.Error
	if errors.As(e, &ne) {
		if ne.Timeout() {
			return "timeout"
		}
		return "network"
	}
	return "protocol_or_io"
}

func reportAction(ctx context.Context, generation uint64, service, action, phase string, start time.Time, httpStatus int, result *error) {
	elapsed := time.Since(start)
	category := errorCategory(*result)
	if *result != nil {
		*result = &ActionError{Service: service, Action: action, Phase: phase, Category: category, Elapsed: elapsed, cause: *result}
	}
	attrs := []any{"component", "sonos", "generation", generation, "service", service, "action", action, "phase", phase, "elapsed_ms", elapsed.Milliseconds(), "error_category", category, "http_status", httpStatus}
	var fault *SOAPError
	if errors.As(*result, &fault) {
		if code, e := strconv.Atoi(fault.Code); e == nil {
			attrs = append(attrs, "upnp_code", code)
		}
	}
	if *result != nil && category != "canceled" {
		slog.WarnContext(ctx, "Sonos request failed", attrs...)
	} else if elapsed >= 250*time.Millisecond {
		slog.InfoContext(ctx, "Sonos request slow", attrs...)
	} else {
		slog.DebugContext(ctx, "Sonos request complete", attrs...)
	}
}

// contextMutex preserves transport serialization while honoring a caller's
// deadline when a background discovery/observation already owns the controller.
type contextMutex struct{ gate chan struct{} }

func (m *contextMutex) Lock()   { m.gate <- struct{}{} }
func (m *contextMutex) Unlock() { <-m.gate }
func (m *contextMutex) LockContext(ctx context.Context) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	select {
	case m.gate <- struct{}{}:
		if e := ctx.Err(); e != nil {
			m.Unlock()
			return e
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (c *Controller) lock(ctx context.Context, action string) (e error) {
	start := time.Now()
	e = c.mu.LockContext(ctx)
	if e != nil || time.Since(start) >= 250*time.Millisecond {
		reportAction(ctx, c.attempted.Load(), "controller", action, "serialization", start, 0, &e)
	}
	return e
}
