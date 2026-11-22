//go:build !gmem_probe

package main

import (
	"context"
	"errors"
)

func evaluateShadow(context.Context, evaluationFixture, *report) error {
	return errors.New("gmem shadow evaluation requires go run -tags=gmem_probe")
}
