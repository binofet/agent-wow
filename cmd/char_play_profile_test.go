package cmd

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProfileListenIsOffByDefaultAndLoopbackOnly(t *testing.T) {
	none := func(string) string { return "" }
	if got, err := profileListenAddress("", false, none); got != "" || err != nil {
		t.Fatal("profiling is on by default", got, err)
	}
	from := func(value string) func(string) string {
		return func(name string) string {
			if name == "AGENT_WOW_PROFILE_LISTEN" {
				return value
			}
			return ""
		}
	}
	if got, err := profileListenAddress("", false, from("127.0.0.1:6190")); got != "127.0.0.1:6190" || err != nil {
		t.Fatal("environment fallback", got, err)
	}
	// An explicit empty flag turns the environment's value off.
	if got, err := profileListenAddress("", true, from("127.0.0.1:6190")); got != "" || err != nil {
		t.Fatal("explicit empty flag", got, err)
	}
	for _, good := range []string{"127.0.0.1:6190", "127.83.41.1:0", "[::1]:6190"} {
		if got, err := profileListenAddress(good, true, none); got != good || err != nil {
			t.Errorf("%s: %q %v", good, got, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:6190", ":6190", "192.168.1.5:6190", "localhost:6190", "example.com:6190", "[::]:6190", "127.0.0.1", "127.0.0.1:port", "127.0.0.1:70000"} {
		if got, err := profileListenAddress(bad, true, none); err == nil {
			t.Errorf("%s was accepted as %q", bad, got)
		}
	}
}

func TestProfilingServesCPUAndHeapAndStops(t *testing.T) {
	bound, stop, err := startProfiling("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(bound, "127.0.0.1:") || strings.HasSuffix(bound, ":0") {
		t.Fatal("bound", bound)
	}
	get := func(path string) (int, []byte) {
		t.Helper()
		response, err := http.Get("http://" + bound + path)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return response.StatusCode, body
	}
	if status, body := get("/debug/pprof/heap"); status != 200 || len(body) == 0 {
		t.Fatal("heap", status, len(body))
	}
	// A one second CPU profile, in the gzip-compressed pprof format.
	if status, body := get("/debug/pprof/profile?seconds=1"); status != 200 || len(body) < 2 || body[0] != 0x1f || body[1] != 0x8b {
		t.Fatal("cpu profile", status, len(body))
	}
	if status, _ := get("/debug/pprof/goroutine?debug=1"); status != 200 {
		t.Fatal("goroutine", status)
	}
	if status, _ := get("/debug/pprof/cmdline"); status != 404 {
		t.Fatal("the command line is served", status)
	}
	if status, _ := get("/"); status != 404 {
		t.Fatal("something else is served at the root", status)
	}
	stop()
	if _, err := http.Get("http://" + bound + "/debug/pprof/heap"); err == nil {
		t.Fatal("still serving after stop")
	}
}
