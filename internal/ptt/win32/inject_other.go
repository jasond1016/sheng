//go:build !windows

package win32

import (
	"context"
	"errors"

	"sheng/internal/ptt"
)

// Injector is a stub on non-Windows platforms.
type Injector struct{}

// NewInjector constructs a stub Injector on non-Windows platforms.
func NewInjector() *Injector { return &Injector{} }

// Close is a no-op on non-Windows platforms.
func (i *Injector) Close() {}

// Inject reports unsupported on non-Windows platforms.
func (i *Injector) Inject(context.Context, string, ptt.InjectOptions) (ptt.InjectResult, error) {
	return ptt.InjectResult{}, errors.New("text injection is only supported on Windows")
}
