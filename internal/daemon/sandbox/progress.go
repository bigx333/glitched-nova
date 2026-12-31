package sandbox

import "context"

// ProgressFunc receives live environment provisioning progress updates.
type ProgressFunc func(step, label, detail, phase string)

type endHungKey struct{}

// WithHungNovadEnded has a setup end a novad that doesn't answer. Without that, it
// may be busy with the user's work, and stays.
func WithHungNovadEnded(ctx context.Context) context.Context {
	return context.WithValue(ctx, endHungKey{}, true)
}

// EndsHungNovad reports whether ctx is of WithHungNovadEnded.
func EndsHungNovad(ctx context.Context) bool { return ctx.Value(endHungKey{}) != nil }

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
