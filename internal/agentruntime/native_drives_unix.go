//go:build !windows

package agentruntime

import (
	"errors"

	p "work-studio/pkg/agentprotocol"
)

func nativeDrives() (p.FileReply, error) {
	return p.FileReply{}, errors.ErrUnsupported
}
