//go:build !windows

package runner

import (
	"context"
	"time"
)

// warmPool is a no-op outside Windows: process startup there is cheap enough.
type warmPool struct{}

func newWarmPool(string, []string) *warmPool { return nil }

func (p *warmPool) start() {}
func (p *warmPool) close() {}
func (p *warmPool) run(context.Context, string, string, map[string]string, time.Duration) (string, string, int, bool, bool) {
	return "", "", 0, false, false
}
