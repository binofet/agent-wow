package main

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// The recorder passes an empty epoll set for this take only. Event data
// identifies conditions, never descriptor numbers in the recorder process.
const (
	viewerPresent = 1
	viewerExtra   = 2
	viewerLost    = 3
)

func watchSocket(epoll int, socket any, tag int32, events uint32) error {
	sc, ok := socket.(syscall.Conn)
	if !ok {
		return errors.New("viewer watch requires a local TCP socket")
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return err
	}
	var addErr error
	if err := raw.Control(func(fd uintptr) {
		addErr = unix.EpollCtl(epoll, unix.EPOLL_CTL_ADD, int(fd), &unix.EpollEvent{Events: events, Fd: tag})
	}); err != nil {
		return err
	}
	return addErr
}

type watchedWorld struct {
	net.Conn
	withdraw func()
}

func (w *watchedWorld) Close() error {
	// A local close removes the TCP watch. Withdraw first, including when
	// the scene sender closes the connection before serveWorld returns.
	w.withdraw()
	return w.Conn.Close()
}

func serveWatchedWorld(ctx context.Context, epoll int, listener net.Listener, handle func(context.Context, net.Conn) error) error {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	conn, err := listener.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	// Never drain a second connection. FIN, reset and queued replacements
	// are level-triggered even while the handler is blocked elsewhere.
	if err := watchSocket(epoll, listener, viewerExtra, unix.EPOLLIN); err != nil {
		return err
	}
	if err := watchSocket(epoll, conn, viewerLost, unix.EPOLLRDHUP); err != nil {
		return err
	}
	// A positive event exists only while this observer owns this socket.
	// Unlike EPOLLOUT it does not disappear under TCP backpressure. Neither
	// socket nor the eventfd itself is transferred to the recorder.
	life, err := unix.Eventfd(1, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		return err
	}
	world := &watchedWorld{conn, sync.OnceFunc(func() { _ = unix.Close(life) })}
	defer world.withdraw()
	if err := unix.EpollCtl(epoll, unix.EPOLL_CTL_ADD, life, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: viewerPresent}); err != nil {
		return err
	}
	closeWorld := context.AfterFunc(ctx, func() { _ = world.Close() })
	defer closeWorld()
	return handle(ctx, world)
}
