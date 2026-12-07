package conversation

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"time"

	"github.com/tim5wang/godex/internal/platform/logger"
)

// retry policies are per-failure-class. Rate limiting (HTTP 429) means the
// provider wants us to back off for a long time, while 5xx/network failures are
// usually momentary and clear far faster. Sharing one base/cap for both makes
// either the rate-limit path give up too early or the transient path stall a
// turn for far too long.
const (
	// maxRetryAfterDelay bounds a server supplied Retry-After header. A provider
	// answering "Retry-After: 3600" must not park the caller for an hour.
	maxRetryAfterDelay = 60 * time.Second
)

// retryClass identifies which backoff policy applies to a retryable failure.
type retryClass int

const (
	retryClassNone retryClass = iota
	// retryClassRateLimit covers HTTP 429: the provider is throttling us and a
	// long, slow backoff is the only way out.
	retryClassRateLimit
	// retryClassTransient covers 5xx, 408, timeouts and truncated streams:
	// momentary failures where a short backoff usually succeeds.
	retryClassTransient
	retryClassCount
)

// retryPolicy is the backoff configuration for one failure class.
type retryPolicy struct {
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
}

// retryPolicies holds the policy per class.
type retryPolicies struct {
	rateLimit retryPolicy
	transient retryPolicy
}

// defaultRetryPolicies returns the shipped defaults.
//
// Rate limit: base 2s, cap 60s, 5 retries. Quota windows are commonly per
// minute, so a 60s ceiling matches the longest wait that can still be useful
// inside one turn; equal jitter then waits ~1s,2,4,8,16..32s (avg ~31s total).
// Transient: base 500ms, cap 8s, 3 retries. A blip clears in seconds and turn
// latency matters, so total added wait stays below ~3.5s.
func defaultRetryPolicies() retryPolicies {
	return retryPolicies{
		rateLimit: retryPolicy{maxRetries: 5, baseDelay: 2 * time.Second, maxDelay: 60 * time.Second},
		transient: retryPolicy{maxRetries: 3, baseDelay: 500 * time.Millisecond, maxDelay: 8 * time.Second},
	}
}

// forClass returns the policy for a failure class, falling back to the
// transient policy for unknown classes.
func (p retryPolicies) forClass(class retryClass) retryPolicy {
	switch class {
	case retryClassRateLimit:
		return p.rateLimit
	default:
		return p.transient
	}
}

// retryDelayPlan is the outcome of the backoff computation.
type retryDelayPlan struct {
	// Delay is how long to wait before the next attempt.
	Delay time.Duration
	// FromRetryAfter reports that the server header won over local backoff.
	FromRetryAfter bool
	// ClampedRetryAfter carries the raw server value when it exceeded
	// maxRetryAfterDelay and was capped (zero otherwise).
	ClampedRetryAfter time.Duration
}

// planRetryDelay is the pure backoff computation: no clock, no globals, no I/O.
// attempt is the per-class retry ordinal (0 for the first retry), class picks the
// policy, retryAfter is the raw Retry-After header, and rnd must return a value
// in [0,1) and is only consulted when local backoff applies. A nil rnd falls back
// to math/rand so a caller can never accidentally disable jitter.
//
// Jitter is equal jitter: delay = ceil/2 + rnd * ceil/2 where
// ceil = min(maxDelay, base*2^attempt). Full jitter (uniform in [0,ceil]) is the
// stronger anti-herd choice, but it permits a near-zero wait, which for a 429
// immediately re-hits the limiter. Equal jitter keeps a guaranteed floor while
// still spreading concurrent callers across a window.
func planRetryDelay(attempt int, class retryClass, policies retryPolicies, retryAfter string, rnd func() float64) retryDelayPlan {
	if serverDelay, ok := parseRetryAfter(retryAfter); ok {
		// Retry-After always wins over local backoff, but it is bounded on both
		// ends so a bogus value cannot hang or busy-spin the caller.
		if serverDelay < 0 {
			serverDelay = 0
		}
		if serverDelay > maxRetryAfterDelay {
			return retryDelayPlan{
				Delay:             maxRetryAfterDelay,
				FromRetryAfter:    true,
				ClampedRetryAfter: serverDelay,
			}
		}
		return retryDelayPlan{Delay: serverDelay, FromRetryAfter: true}
	}

	policy := policies.forClass(class)
	ceiling := backoffCeiling(policy.baseDelay, policy.maxDelay, attempt)
	if ceiling <= 0 {
		return retryDelayPlan{}
	}
	floor := ceiling / 2
	if rnd == nil {
		rnd = rand.Float64
	}
	factor := rnd()
	if factor < 0 {
		factor = 0
	}
	if factor > 1 {
		factor = 1
	}
	return retryDelayPlan{Delay: floor + time.Duration(float64(floor)*factor)}
}

// backoffCeiling returns min(maxDelay, base*2^attempt) without overflowing.
func backoffCeiling(base, maxDelay time.Duration, attempt int) time.Duration {
	if base <= 0 {
		return 0
	}
	if attempt < 0 {
		attempt = 0
	}
	ceiling := base
	for i := 0; i < attempt; i++ {
		if maxDelay > 0 && ceiling >= maxDelay {
			break
		}
		if ceiling > time.Duration(1<<62) {
			break
		}
		ceiling *= 2
	}
	if maxDelay > 0 && ceiling > maxDelay {
		return maxDelay
	}
	return ceiling
}

// retryClassForError maps a retryable error onto its backoff class. It never
// widens the retry boundary: retryClassNone means shouldRetryError would also
// say no.
func retryClassForError(err error) retryClass {
	if err == nil || !shouldRetryError(err) {
		return retryClassNone
	}
	var statusErr *apiStatusError
	if errors.As(err, &statusErr) {
		if statusErr.StatusCode == http.StatusTooManyRequests {
			return retryClassRateLimit
		}
		if statusErr.StatusCode >= 500 {
			return retryClassTransient
		}
		switch statusErr.StatusCode {
		case http.StatusRequestTimeout, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return retryClassTransient
		}
	}
	return retryClassTransient
}

// maxRetryTotalWait bounds the cumulative backoff a single call may spend. The
// per-class counts and caps already imply a smaller ceiling (~65s worst case),
// so this only guards future policy edits.
const maxRetryTotalWait = 90 * time.Second

// retryController tracks retry budget for one Call/Stream invocation. It keeps
// the loop bookkeeping out of the retry path so the backoff math stays pure.
type retryController struct {
	policies     retryPolicies
	rnd          func() float64
	usedPerClass [retryClassCount]int
	totalRetries int
	waited       time.Duration
}

func newRetryController(policies retryPolicies, rnd func() float64) *retryController {
	return &retryController{policies: policies, rnd: rnd}
}

// next decides whether another attempt is allowed after err, and how long to
// wait first. ok is false when the caller must stop and return err: the error is
// not retryable, the class budget is spent, the cumulative wait would exceed
// maxRetryTotalWait, or the context deadline cannot absorb the wait.
func (r *retryController) next(ctx context.Context, err error, retryAfter string) (time.Duration, bool) {
	class := retryClassForError(err)
	if class == retryClassNone {
		return 0, false
	}
	policy := r.policies.forClass(class)
	if r.usedPerClass[class] >= policy.maxRetries {
		return 0, false
	}
	plan := planRetryDelay(r.usedPerClass[class], class, r.policies, retryAfter, r.rnd)
	if plan.ClampedRetryAfter > 0 {
		logger.Warnf("LLM retry-after %s exceeds %s cap, clamping", plan.ClampedRetryAfter, maxRetryAfterDelay)
	}
	if r.waited+plan.Delay > maxRetryTotalWait {
		return 0, false
	}
	// Never start a backoff that the remaining context time cannot cover; the
	// sleep would just burn the deadline and return the same error later.
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline); remaining <= plan.Delay {
			return 0, false
		}
	}
	r.usedPerClass[class]++
	r.totalRetries++
	r.waited += plan.Delay
	return plan.Delay, true
}
