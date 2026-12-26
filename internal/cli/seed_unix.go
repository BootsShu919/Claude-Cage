//go:build !windows && !cage_cloud

package cli

import (
	"context"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func prepareSeed(context.Context, string, *vm.Instance, bool) (bool, error) {
	return false, nil
}
