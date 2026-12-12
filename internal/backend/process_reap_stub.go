//go:build !darwin

package backend

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// Only macOS runs native jobs whose leftovers are reaped. Elsewhere the
// backend behaves as before: a surviving group keeps its slot.
const reapSupported = false

var errReapUnsupported = errors.New("leftover reaping is supported on macOS only")

func listProcs() ([]procInfo, error)                                { return nil, errReapUnsupported }
func readEvidence(int) (procEvidence, error)                        { return procEvidence{}, errReapUnsupported }
func signalVerified(leftover, syscall.Signal) bool                  { return false }
func endLeftovers(context.Context, []leftover, time.Duration) error { return errReapUnsupported }
