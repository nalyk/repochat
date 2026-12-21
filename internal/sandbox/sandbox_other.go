//go:build !linux || (!amd64 && !arm64)

package sandbox

import (
	"context"
	"errors"
)

// Run refuses: there is no supported isolation on this system.
func Run(_ context.Context, s Spec) (*Result, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	return nil, &LayerError{"system", errors.New("isolated execution needs Linux on amd64 or arm64")}
}

// Policy is empty: nothing can be enforced here.
func Policy(Spec) string { return "" }
