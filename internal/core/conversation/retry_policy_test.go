package conversation

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tim5wang/godex/internal/contracts/protocol"
)

// useFastRetries keeps the real per-class policy shape while shrinking the
// waits, so retry-loop tests stay fast without depending on wall-clock backoff.
func useFastRetries(client *Client) {
	client.policies = retryPolicies{
		rateLimit: retryPolicy{maxRetries: 2, baseDelay: time.Millisecond, maxDelay: 2 * time.Millisecond},
		transient: retryPolicy{maxRetries: 2, baseDelay: time.Millisecond, maxDelay: 2 * time.Millisecond},
	}
	client.rnd = func() float64 { return 0 }
}

// fixedRand returns a constant jitter source.
func fixedRand(value float64) func() float64 {
	return func() float64 { return value }
}

func TestPlanRetryDelayAppliesEqualJitterWithinBounds(t *testing.T) {
	policies := defaultRetryPolicies()

	// Equal jitter: delay in [ceil/2, ceil] where ceil = min(cap, base*2^attempt).
	cases := []struct {
		name    string
		class   retryClass
		attempt int
		ceil    time.Duration
	}{
		{"rate limit attempt 0", retryClassRateLimit, 0, 2 * time.Second},
		{"rate limit attempt 1", retryClassRateLimit, 1, 4 * time.Second},
		{"rate limit attempt 5 capped", retryClassRateLimit, 5, 60 * time.Second},
		{"rate limit attempt 40 capped", retryClassRateLimit, 40, 60 * time.Second},
		{"transient attempt 0", retryClassTransient, 0, 500 * time.Millisecond},
		{"transient attempt 2", retryClassTransient, 2, 2 * time.Second},
		{"transient attempt 6 capped", retryClassTransient, 6, 8 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			low := planRetryDelay(tc.attempt, tc.class, policies, "", fixedRand(0)).Delay
			high := planRetryDelay(tc.attempt, tc.class, policies, "", fixedRand(0.999999)).Delay
			if want := tc.ceil / 2; low != want {
				t.Fatalf("expected floor %s for rnd=0, got %s", want, low)
			}
			if high < low || high > tc.ceil {
				t.Fatalf("expected delay in [%s,%s], got %s", low, tc.ceil, high)
			}
		})
	}
}

func TestPlanRetryDelayJittersSameAttempt(t *testing.T) {
	policies := defaultRetryPolicies()
	seen := map[time.Duration]struct{}{}
	for i := 0; i < 32; i++ {
		delay := planRetryDelay(2, retryClassRateLimit, policies, "", nil).Delay
		if delay < 4*time.Second || delay > 8*time.Second {
			t.Fatalf("delay %s outside equal-jitter window [4s,8s]", delay)
		}
		seen[delay] = struct{}{}
	}
	if len(seen) < 2 {
		t.Fatalf("expected jitter to vary the delay for the same attempt, got a single value %v", seen)
	}
}

func TestPlanRetryDelayRetryAfterWinsAndIsClamped(t *testing.T) {
	policies := defaultRetryPolicies()

	plan := planRetryDelay(0, retryClassTransient, policies, "3", nil)
	if !plan.FromRetryAfter || plan.Delay != 3*time.Second {
		t.Fatalf("expected Retry-After to win with 3s, got %+v", plan)
	}

	clamped := planRetryDelay(0, retryClassTransient, policies, "3600", nil)
	if !clamped.FromRetryAfter || clamped.Delay != maxRetryAfterDelay {
		t.Fatalf("expected 3600s Retry-After clamped to %s, got %+v", maxRetryAfterDelay, clamped)
	}
	if clamped.ClampedRetryAfter != time.Hour {
		t.Fatalf("expected the raw 1h value to be reported for the warn log, got %s", clamped.ClampedRetryAfter)
	}

	zero := planRetryDelay(0, retryClassRateLimit, policies, "0", nil)
	if zero.Delay != 0 || !zero.FromRetryAfter {
		t.Fatalf("expected Retry-After 0 to be honored, got %+v", zero)
	}

	negative := planRetryDelay(0, retryClassRateLimit, policies, "-5", nil)
	if negative.Delay != 0 {
		t.Fatalf("expected negative Retry-After floored at 0, got %+v", negative)
	}

	// An unparsable header falls back to local backoff.
	fallback := planRetryDelay(0, retryClassRateLimit, policies, "not-a-date", fixedRand(0))
	if fallback.FromRetryAfter || fallback.Delay != time.Second {
		t.Fatalf("expected local backoff for a bogus header, got %+v", fallback)
	}
}

func TestRetryClassForErrorSeparatesRateLimitFromServerErrors(t *testing.T) {
	cases := []struct {
		name  string
		err   error
		class retryClass
	}{
		{"429 rate limit", &apiStatusError{StatusCode: http.StatusTooManyRequests}, retryClassRateLimit},
		{"503 service unavailable", &apiStatusError{StatusCode: http.StatusServiceUnavailable}, retryClassTransient},
		{"500 server error", &apiStatusError{StatusCode: 500}, retryClassTransient},
		{"408 request timeout", &apiStatusError{StatusCode: http.StatusRequestTimeout}, retryClassTransient},
		{"400 permanent", &apiStatusError{StatusCode: http.StatusBadRequest}, retryClassNone},
		{"context canceled", context.Canceled, retryClassNone},
		{"context deadline", context.DeadlineExceeded, retryClassNone},
		{"nil", nil, retryClassNone},
	}
	for _, tc := range cases {
		if got := retryClassForError(tc.err); got != tc.class {
			t.Fatalf("%s: expected class %v, got %v", tc.name, tc.class, got)
		}
	}

	policies := defaultRetryPolicies()
	if policies.rateLimit.baseDelay == policies.transient.baseDelay || policies.rateLimit.maxDelay == policies.transient.maxDelay {
		t.Fatalf("expected 429 and 5xx to use distinct base/cap, got %+v", policies)
	}
	if policies.rateLimit.baseDelay <= policies.transient.baseDelay {
		t.Fatalf("expected rate-limit backoff to start slower than transient, got %+v", policies)
	}
}

func TestRetryControllerRespectsPerClassBudgets(t *testing.T) {
	controller := newRetryController(defaultRetryPolicies(), fixedRand(0))
	rateLimitErr := &apiStatusError{StatusCode: http.StatusTooManyRequests}

	used := 0
	for {
		delay, ok := controller.next(context.Background(), rateLimitErr, "")
		if !ok {
			break
		}
		if delay <= 0 || delay > maxRetryAfterDelay {
			t.Fatalf("unexpected delay %s", delay)
		}
		used++
	}
	if want := defaultRetryPolicies().rateLimit.maxRetries; used != want {
		t.Fatalf("expected %d rate-limit retries, got %d", want, used)
	}
	if controller.waited > maxRetryTotalWait {
		t.Fatalf("expected cumulative wait under %s, got %s", maxRetryTotalWait, controller.waited)
	}

	transient := newRetryController(defaultRetryPolicies(), fixedRand(0))
	used = 0
	for {
		if _, ok := transient.next(context.Background(), &apiStatusError{StatusCode: 500}, ""); !ok {
			break
		}
		used++
	}
	if want := defaultRetryPolicies().transient.maxRetries; used != want {
		t.Fatalf("expected %d transient retries, got %d", want, used)
	}
	if transient.waited > 4*time.Second {
		t.Fatalf("expected transient total wait to stay small, got %s", transient.waited)
	}
}

func TestRetryControllerStopsWhenContextDeadlineTooShort(t *testing.T) {
	controller := newRetryController(defaultRetryPolicies(), fixedRand(0))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	// The first rate-limit backoff is 1s, far more than the 100ms left.
	if delay, ok := controller.next(ctx, &apiStatusError{StatusCode: http.StatusTooManyRequests}, ""); ok {
		t.Fatalf("expected retry to be refused when context deadline cannot cover delay %s", delay)
	}
	if controller.totalRetries != 0 {
		t.Fatalf("expected no retry budget consumed, got %d", controller.totalRetries)
	}

	// A generous deadline still allows the retry.
	ctx2, cancel2 := context.WithTimeout(context.Background(), time.Minute)
	defer cancel2()
	if _, ok := controller.next(ctx2, &apiStatusError{StatusCode: http.StatusTooManyRequests}, ""); !ok {
		t.Fatal("expected retry to be allowed with a one-minute deadline")
	}
}

func TestRetryControllerHonorsRetryAfterClamp(t *testing.T) {
	controller := newRetryController(defaultRetryPolicies(), fixedRand(0))
	delay, ok := controller.next(context.Background(), &apiStatusError{StatusCode: http.StatusTooManyRequests}, "3600")
	if !ok {
		t.Fatal("expected clamped Retry-After to still schedule a retry")
	}
	if delay != maxRetryAfterDelay {
		t.Fatalf("expected Retry-After clamped to %s, got %s", maxRetryAfterDelay, delay)
	}
}

func TestClientCallStopsWhenDeadlineCannotCoverBackoff(t *testing.T) {
	client := NewClient("http://example.com", "test-key", 5*time.Second)
	client.rnd = fixedRand(0)
	var attempts atomic.Int32
	client.httpClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		attempts.Add(1)
		return &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader("rate limited")),
		}, nil
	})
	slept := time.Duration(-1)
	client.sleep = func(ctx context.Context, delay time.Duration) error {
		slept = delay
		return nil
	}

	// 100ms left, first 429 backoff is >= 1s: must return instead of waiting.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.Call(ctx, protocol.Request{Model: "test-model"})
	if err == nil {
		t.Fatal("expected call to fail")
	}
	if attempts.Load() != 1 {
		t.Fatalf("expected a single attempt, got %d", attempts.Load())
	}
	if slept >= 0 {
		t.Fatalf("expected no sleep when the deadline cannot cover it, slept %s", slept)
	}
	if elapsed := time.Since(start); elapsed > 50*time.Millisecond {
		t.Fatalf("expected an immediate return, took %s", elapsed)
	}
}
