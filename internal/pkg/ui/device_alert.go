package ui

import "context"

type deviceAlertCtxKey struct{}

// WithDeviceAlert stamps a lazy "devices needing attention" counter onto the
// request context: new browsers signed in to this account, and browsers
// waiting for this person's approval. Lazy so only rendered pages pay for it.
func WithDeviceAlert(ctx context.Context, count func() int) context.Context {
	return context.WithValue(ctx, deviceAlertCtxKey{}, count)
}

// DeviceAlertCount returns the counter, 0 when nothing was stamped.
func DeviceAlertCount(ctx context.Context) int {
	if f, ok := ctx.Value(deviceAlertCtxKey{}).(func() int); ok && f != nil {
		return f()
	}
	return 0
}
