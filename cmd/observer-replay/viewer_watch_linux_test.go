package main

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"

	"golang.org/x/sys/unix"
)

// The recorder only samples the inherited epoll set. It never holds the
// connection open and never needs to read from a viewer socket.
func TestWatchedWorld(t *testing.T) {
	for _, end := range []string{"fin", "extra", "local", "return"} {
		t.Run(end, func(t *testing.T) {
			epoll, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(epoll)
			observer, err := unix.Dup(epoll)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(observer)
			listener, err := listenLocal(0)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			dial := func() *net.TCPConn {
				t.Helper()
				c, err := net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = c.Close() })
				return c
			}
			events := func() map[int32]uint32 {
				t.Helper()
				var ready [3]unix.EpollEvent
				n, err := unix.EpollWait(epoll, ready[:], 0)
				if err != nil {
					t.Fatal(err)
				}
				got := make(map[int32]uint32)
				for _, event := range ready[:n] {
					got[event.Fd] = event.Events
				}
				return got
			}
			if len(events()) != 0 {
				t.Fatal("viewer reported before accept")
			}
			client := dial()
			err = serveWatchedWorld(t.Context(), observer, listener, func(_ context.Context, conn net.Conn) error {
				for range 2 {
					if got := events(); len(got) != 1 || got[viewerPresent] != unix.EPOLLIN {
						t.Fatalf("missing continuous proof: %v", got)
					}
				}
				switch end {
				case "fin":
					if err := client.CloseWrite(); err != nil {
						t.Fatal(err)
					}
					if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
						t.Fatalf("expected EOF, got %v", err)
					}
					for range 2 {
						if got := events(); got[viewerLost]&unix.EPOLLRDHUP == 0 {
							t.Fatalf("EOF invisible while listener and handler still live: %v", got)
						}
					}
				case "extra":
					dial()
					for range 2 {
						if got := events(); got[viewerExtra]&unix.EPOLLIN == 0 {
							t.Fatalf("queued replacement invisible: %v", got)
						}
					}
				case "local":
					if err := conn.Close(); err != nil {
						t.Fatal(err)
					}
					if got := events(); got[viewerPresent] != 0 {
						t.Fatalf("proof survived local close: %v", got)
					}
				}
				return io.EOF
			})
			if !errors.Is(err, io.EOF) {
				t.Fatalf("lost handler outcome: %v", err)
			}
			if got := events(); got[viewerPresent] != 0 {
				t.Fatalf("listener alone retained proof: %v", got)
			}
		})
	}
}
