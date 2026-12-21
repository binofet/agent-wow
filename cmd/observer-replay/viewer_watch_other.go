//go:build !linux

package main

import (
	"context"
	"errors"
	"net"
)

func serveWatchedWorld(context.Context, int, net.Listener, func(context.Context, net.Conn) error) error {
	return errors.New("viewer watch requires Linux")
}
