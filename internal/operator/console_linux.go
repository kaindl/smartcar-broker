//go:build linux

package operator

import (
	"context"
	"errors"
)

// LinuxOperatorAuthorizer authorizes the socket owner and its designated group.
type LinuxOperatorAuthorizer struct {
	OwnerUID uint32
	GroupID  uint32
}

func (a LinuxOperatorAuthorizer) AuthorizeConsole(ctx context.Context, peer ConsolePeer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if peer.PID <= 0 {
		return errors.New("missing Unix-socket peer process identity")
	}
	if peer.UID == a.OwnerUID || peer.GID == a.GroupID {
		return nil
	}
	for _, group := range peer.Groups {
		if group == a.GroupID {
			return nil
		}
	}
	return errors.New("Unix-socket peer is not an authorized operator")
}

var _ ConsoleAuthorizer = LinuxOperatorAuthorizer{}
