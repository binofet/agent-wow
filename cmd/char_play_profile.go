package cmd

import (
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"strconv"
	"time"
)

// profileListenAddress resolves the --profile-listen flag and its
// environment fallback. Empty means profiling is off. Only a loopback
// address is accepted: a profile shows what the process is doing and must not
// be reachable from another machine.
func profileListenAddress(value string, set bool, env func(string) string) (string, error) {
	if !set {
		value = env("AGENT_WOW_PROFILE_LISTEN")
	}
	if value == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(value)
	if err != nil {
		return "", fmt.Errorf("--profile-listen needs host:port: %w", err)
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", fmt.Errorf("--profile-listen port %q: %w", port, err)
	}
	// A literal address only: a name could resolve anywhere.
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return "", fmt.Errorf("--profile-listen host %q is not a loopback address (use 127.0.0.1 or ::1)", host)
	}
	return value, nil
}

// startProfiling serves Go's CPU, heap and related profiles on a loopback
// address until stop is called. It returns the address actually bound, which
// differs from the request when the port was 0. Nothing is sampled until a
// profile is asked for, so an idle listener costs the process nothing.
//
//	go tool pprof 'http://127.0.0.1:6190/debug/pprof/profile?seconds=30'
//	go tool pprof http://127.0.0.1:6190/debug/pprof/heap
func startProfiling(address string) (bound string, stop func(), err error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return "", nil, fmt.Errorf("--profile-listen: %w", err)
	}
	// A mux of its own: nothing else registered on the default one is
	// exposed here. The command line is left out; it names local paths.
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index) // heap, allocs, goroutine
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.HandleFunc("/debug/pprof/cmdline", http.NotFound)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(listener) }()
	return listener.Addr().String(), func() { _ = server.Close(); <-done }, nil
}
