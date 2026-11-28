package config

import (
	"errors"
	"path/filepath"
	"strings"
)

const DefaultSocketPath = "/run/smartcar-broker/operator.sock"

func (d Deployment) SocketPath() (string, error) {
	path := DefaultSocketPath
	if d.Operator.SocketPath != nil {
		path = *d.Operator.SocketPath
	}
	if path == "" || strings.ContainsRune(path, '\x00') {
		return "", errors.New("operator.socket_path is invalid")
	}
	absolute, err := filepath.Abs(path)
	if err != nil || len(absolute) >= 108 {
		return "", errors.New("operator.socket_path is invalid or too long")
	}
	return path, nil
}
