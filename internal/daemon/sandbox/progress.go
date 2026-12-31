package sandbox

import "context"

// ProgressFunc receives live environment provisioning progress updates.
type ProgressFunc func(step, label, detail, phase string)

type progressKey struct{}

// WithProgress attaches a ProgressFunc to ctx so sandbox operations can stream
// granular setup steps without changing exported function signatures.
func WithProgress(ctx context.Context, fn ProgressFunc) context.Context {
	if ctx == nil || fn == nil {
		return ctx
	}
	return context.WithValue(ctx, progressKey{}, fn)
}

// withoutProgress suppresses progress callbacks for internal sub-operations
// (such as temporary builder VMs inside EnsureBaseSnapshot).
func withoutProgress(ctx context.Context) context.Context {
	if ctx == nil {
		return nil
	}
	return context.WithValue(ctx, progressKey{}, ProgressFunc(nil))
}

// ReportProgress invokes the ProgressFunc attached to ctx, if any.
func ReportProgress(ctx context.Context, step, label, detail, phase string) {
	if ctx == nil {
		return
	}
	if fn, ok := ctx.Value(progressKey{}).(ProgressFunc); ok && fn != nil {
		fn(step, label, detail, phase)
	}
}
