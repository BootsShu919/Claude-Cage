//go:build !windows && !cage_cloud

package cli

import (
	"context"
	"io"

	"github.com/Lee-xeo/Claude-Cage/internal/vm"
)

func prepareSeed(context.Context, string, *vm.Instance, bool, io.Writer) (bool, error) {
	return false, nil
}
