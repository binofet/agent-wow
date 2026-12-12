// stream-director gives every agent in a fleet a live view and writes only
// the most relevant streams to disk.
//
//	stream-director run --roster roster.json --spool-root DIR --live-root DIR --clips DIR --rules rules.lua
//	stream-director status
//	stream-director start|stop|pin|unpin|auto <Character>
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

//go:embed index.html
var indexPage []byte

var safeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{1,31}$`)

const defaultListen = "127.0.0.1:8790"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch command := os.Args[1]; command {
	case "run":
		err = run(os.Args[2:])
	case "status":
		err = showStatus(os.Args[2:])
	case "start", "stop", "pin", "unpin", "auto":
		err = control(command, os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "stream-director:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  stream-director run --roster FILE --spool-root DIR --live-root DIR --clips DIR --rules FILE [--listen 127.0.0.1:8790]
  stream-director status [--json]
  stream-director start|stop|pin|unpin|auto <Character>`)
	os.Exit(2)
}

func run(arguments []string) error {
	flags := flag.NewFlagSet("run", flag.ExitOnError)
	roster := flags.String("roster", "", "fleet roster JSON with rows of name, faction, class, guid, rpcPort")
	only := flags.String("only", "", "comma-separated character names to direct, default all")
	spoolRoot := flags.String("spool-root", "", "directory holding <character>/<run>/ recorder spools (record_view.py --spool-dir)")
	liveRoot := flags.String("live-root", "", "directory for the rolling live buffers, best on tmpfs")
	clips := flags.String("clips", "", "directory for recorded clips and ledger.ndjson")
	rulesPath := flags.String("rules", "", "editable Lua scoring rules")
	listen := flags.String("listen", defaultListen, "loopback address for status, control and live playlists")
	ffmpeg := flags.String("ffmpeg", envOr("WB_FFMPEG", "ffmpeg"), "ffmpeg binary")
	libPath := flags.String("ffmpeg-library-path", os.Getenv("WB_GPU_AUDIO_LIBRARY_PATH"), "LD_LIBRARY_PATH for ffmpeg")
	flags.Parse(arguments)
	for name, value := range map[string]string{"--roster": *roster, "--spool-root": *spoolRoot,
		"--live-root": *liveRoot, "--clips": *clips, "--rules": *rulesPath} {
		if value == "" {
			return fmt.Errorf("%s is required", name)
		}
	}
	host, _, err := net.SplitHostPort(*listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("--listen must be a loopback address; publishing streams is a separate decision")
	}
	var names []string
	if *only != "" {
		names = strings.Split(*only, ",")
	}
	rows, err := loadRoster(*roster, names)
	if err != nil {
		return err
	}
	rules, err := LoadRules(*rulesPath)
	if err != nil {
		return err
	}
	defer rules.Close()
	for _, directory := range []string{*liveRoot, *clips} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return err
		}
	}
	ledger := &Ledger{path: filepath.Join(*clips, "ledger.ndjson")}
	if err := ledger.CloseOrphans(time.Now()); err != nil {
		return err
	}
	director := NewDirector(rows, rules, *spoolRoot, *liveRoot, *clips, *ffmpeg, *libPath)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		json.NewEncoder(writer).Encode(director.Status())
	})
	mux.HandleFunc("POST /api/control", func(writer http.ResponseWriter, request *http.Request) {
		var body struct{ Action, Name string }
		if json.NewDecoder(io.LimitReader(request.Body, 4096)).Decode(&body) != nil {
			http.Error(writer, "expected {\"action\":...,\"name\":...}", http.StatusBadRequest)
			return
		}
		message, err := director.Control(body.Action, body.Name)
		writer.Header().Set("Content-Type", "application/json")
		if err != nil {
			writer.WriteHeader(http.StatusConflict)
			json.NewEncoder(writer).Encode(map[string]string{"error": err.Error()})
			return
		}
		json.NewEncoder(writer).Encode(map[string]string{"message": message})
	})
	live := http.StripPrefix("/live/", http.FileServer(http.Dir(*liveRoot)))
	mux.HandleFunc("GET /live/", func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasSuffix(request.URL.Path, ".m3u8") {
			writer.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			writer.Header().Set("Cache-Control", "no-store")
		}
		live.ServeHTTP(writer, request)
	})
	mux.HandleFunc("GET /{$}", func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		writer.Write(indexPage)
	})
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: mux}
	go server.Serve(listener)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	fmt.Fprintf(os.Stderr, "stream-director: %d streams, status and live views on http://%s/\n", len(rows), *listen)
	director.Run(ctx)
	shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return server.Shutdown(shutdown)
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func address(flags *flag.FlagSet) *string {
	return flags.String("addr", envOr("STREAM_DIRECTOR_ADDR", defaultListen), "the running director's address")
}

func control(action string, arguments []string) error {
	flags := flag.NewFlagSet(action, flag.ExitOnError)
	addr := address(flags)
	// Allow the name before or after flags: `start Grukmar --addr ...`.
	var name string
	if len(arguments) > 0 && !strings.HasPrefix(arguments[0], "-") {
		name, arguments = arguments[0], arguments[1:]
	}
	flags.Parse(arguments)
	if name == "" {
		name = flags.Arg(0)
	}
	if name == "" {
		return fmt.Errorf("%s needs a character name", action)
	}
	body, _ := json.Marshal(map[string]string{"action": action, "name": name})
	response, err := http.Post("http://"+*addr+"/api/control", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	var reply map[string]string
	json.NewDecoder(response.Body).Decode(&reply)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", reply["error"])
	}
	fmt.Println(reply["message"])
	return nil
}

func showStatus(arguments []string) error {
	flags := flag.NewFlagSet("status", flag.ExitOnError)
	addr := address(flags)
	raw := flags.Bool("json", false, "print the status document")
	flags.Parse(arguments)
	response, err := http.Get("http://" + *addr + "/api/status")
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if *raw {
		_, err := io.Copy(os.Stdout, response.Body)
		return err
	}
	var status Status
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		return err
	}
	fmt.Printf("%d live, %d recording (always %d, up to %d more) · %s written, %s/h · up %s\n",
		status.Live, status.Recording, status.Settings.Baseline, status.Settings.Extra,
		humanBytes(status.BytesWritten), humanBytes(int64(status.BytesPerHour)),
		(time.Duration(status.Uptime) * time.Second).String())
	if status.RulesError != "" {
		fmt.Println("rules error:", status.RulesError)
	}
	table := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "CHARACTER\tVIEW\tREC\tSCORE\tWHY\tCLIP")
	for _, stream := range status.Streams {
		view := "live"
		if !stream.Live {
			view = stream.Tap.State
			if stream.Tap.Detail != "" {
				view += ": " + stream.Tap.Detail
			}
		}
		recording, clipText := "-", ""
		if stream.Recording {
			recording = "REC"
			clipText = fmt.Sprintf("%s · %.0f s · %s · %s", stream.Trigger, stream.ClipSeconds,
				humanBytes(stream.ClipBytes), filepath.Base(stream.ClipFile))
		}
		if stream.Mode == ModePinned {
			recording += " pinned"
		}
		if stream.HeldSeconds > 0 {
			recording += fmt.Sprintf(" held %.0fs", stream.HeldSeconds)
		}
		if stream.Note != "" {
			clipText = strings.TrimSpace(clipText + " [" + stream.Note + "]")
		}
		why := stream.Reason
		if !stream.Observed {
			why = "client not answering"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%.0f\t%s\t%s\n", stream.Name, view, recording, stream.Score, why, clipText)
	}
	return table.Flush()
}
