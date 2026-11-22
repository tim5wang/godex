//go:build gmem_probe

package backend

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/tim5wang/godex/internal/core/workcontext"
	"github.com/tim5wang/godex/internal/platform/logger"
	"github.com/tim5wang/godex/internal/services/memorymigration"
)

func configuredDesktopRecallShadow() *desktopRecallShadow {
	raw := os.Getenv("GODEX_GMEM_SHADOW_DESKTOP")
	if raw == "" {
		return nil
	}
	var pilot struct {
		TenantID  string `json:"tenant_id"`
		OwnerID   string `json:"owner_id"`
		DesktopID string `json:"desktop_id"`
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&pilot) != nil || dec.Decode(new(any)) != io.EOF ||
		pilot.OwnerID == "" || pilot.DesktopID == "" {
		logger.Warnf("gmem desktop shadow skipped: invalid pilot configuration")
		return nil
	}
	return newDesktopRecallShadow(workcontext.Scope{TenantID: pilot.TenantID, OwnerID: pilot.OwnerID}, pilot.DesktopID,
		func(legacy time.Duration, c memorymigration.DesktopShadowComparison, err error) {
			switch {
			case errors.Is(err, memorymigration.ErrShadowBudget):
				logger.Infof("gmem desktop shadow skipped: snapshot over budget")
			case err != nil:
				logger.Warnf("gmem desktop shadow failed")
			default:
				logger.Infof("gmem desktop shadow: legacy=%d shadow=%d overlap=%d same_order=%t legacy_us=%d projection_us=%d shadow_us=%d",
					c.Legacy, c.Shadow, c.Shared, c.SameOrder, legacy.Microseconds(), c.Projection.Microseconds(), c.Recall.Microseconds())
			}
		})
}

func newDesktopRecallShadow(scope workcontext.Scope, desktop string, report func(time.Duration, memorymigration.DesktopShadowComparison, error)) *desktopRecallShadow {
	inFlight := make(chan struct{}, 1)
	return &desktopRecallShadow{scope: scope, desktop: desktop, sample: func(query string, obs workcontext.RecallObservation, legacy []workcontext.Fact, elapsed time.Duration) {
		select {
		case inFlight <- struct{}{}:
		default:
			return
		}
		go func() {
			defer func() { <-inFlight }()
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			result, err := memorymigration.CompareDesktopRecall(ctx, query, obs, legacy)
			report(elapsed, result, err)
		}()
	}}
}
