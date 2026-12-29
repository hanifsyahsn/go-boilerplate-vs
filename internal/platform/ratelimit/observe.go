package ratelimit

import (
	"context"

	"github.com/hanifsyahsn/go_boilerplate_vs/internal/platform/metrics"
)

// Observe counts l's refusals in metrics.RateLimitRejections under limiter=name (decision 0038): every Take that
// answers not allowed. Errors aren't refusals (the wrappers around l decide what an error means). Reset and Return
// pass through. main wraps every limit with it, outermost, so what is counted is what the caller was told.
func Observe(l Limiter, name string) Limiter {
	metrics.RateLimitRejections.WithLabelValues(name) // served at 0 from the start: the first refusal is an increase
	return &observed{Limiter: l, name: name}
}

type observed struct {
	Limiter
	name string
}

func (o *observed) Take(ctx context.Context, key string) (Decision, error) {
	d, err := o.Limiter.Take(ctx, key)
	if err == nil && !d.Allowed {
		metrics.RateLimitRejections.WithLabelValues(o.name).Inc()
	}
	return d, err
}
