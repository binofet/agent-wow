// Package profiling serves a module's Go profiles when the host asks for them.
//
// Modules run with no network, so the profiles are served on a Unix socket
// in the module's own socket directory, which the host already shares with
// it. Start the client with AGENT_WOW_MODULE_PROFILE=true and read a module's
// CPU profile from the host:
//
//	curl --unix-socket <session dir>/<index>/pprof.sock -o cpu.pb.gz \
//	    'http://module/debug/pprof/profile?seconds=60'
//
// Nothing is sampled until a profile is asked for.
package profiling

import (
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"time"
)

// SocketEnv names the socket a module serves its profiles on. The host sets
// it only when profiling was requested.
const SocketEnv = "AGENT_WOW_MODULE_PROFILE_SOCKET"

// Serve starts the profile server when SocketEnv is set and returns a stop
// function. It never fails the module: a profile is a diagnostic.
func Serve() (stop func()) {
	path := os.Getenv(SocketEnv)
	if path == "" {
		return func() {}
	}
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return func() {}
	}
	// The host runs as another UID; the directory itself stays private.
	_ = os.Chmod(path, 0666)
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.HandleFunc("/debug/pprof/cmdline", http.NotFound)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	return func() { _ = server.Close() }
}
