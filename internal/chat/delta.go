package chat

import "context"

// WithDelta attaches a sink that receives assistant answer fragments as the
// model streams them. Only the final reply stage emits deltas; planning,
// rewriting and structured stages never reach the sink. The callback runs on
// the model's read goroutine and must return quickly.
func WithDelta(ctx context.Context, fn func(string)) context.Context {
	return context.WithValue(ctx, deltaKey{}, fn)
}

type deltaKey struct{}

func deltaSink(ctx context.Context) func(string) {
	fn, _ := ctx.Value(deltaKey{}).(func(string))
	return fn
}
