// Command stream-publisher copies the run owner's approved live views from
// the stream director's rolling buffers to a publication relay.
//
//	stream-publisher run --intent intent.json --live-root DIR --ingest https://relay.example/ingest --token-file FILE
//	stream-publisher check --intent intent.json
//
// It only reads: the intent file, the director's loopback status and
// completed HLS objects of allowlisted views. It never sends the director a
// command, never forwards the director's status, adds no encode, and drops
// a view that falls behind instead of queueing it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "run":
		run(os.Args[2:])
	case "check":
		check(os.Args[2:])
	case "slate-manifest":
		flags := flag.NewFlagSet("slate-manifest", flag.ExitOnError)
		directory := flags.String("slate", "", "slate directory")
		flags.Parse(os.Args[2:])
		slate, err := LoadSlate(*directory)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		encoded, _ := json.MarshalIndent(slate.Manifest(), "", "  ")
		fmt.Println(string(encoded))
	default:
		usage()
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `usage:
  stream-publisher run --intent FILE --live-root DIR --ingest URL --token-file FILE [--slate DIR] [--status http://127.0.0.1:8790/api/status]
  stream-publisher check --intent FILE
  stream-publisher slate-manifest --slate DIR
`)
	os.Exit(2)
}

func check(args []string) {
	flags := flag.NewFlagSet("check", flag.ExitOnError)
	path := flags.String("intent", "", "the run owner's intent file")
	flags.Parse(args)
	intent, err := LoadIntent(*path, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("run %s (%s, %s) %s:", intent.RunID, intent.Kind, intent.Audience, intent.expiryLabel())
	for _, view := range intent.Views {
		fmt.Printf(" %s<-%s", view.ID, view.Source)
	}
	fmt.Println()
}

func (i Intent) expiryLabel() string {
	if i.ExpiresAt == nil {
		return "ongoing"
	}
	return "until " + i.ExpiresAt.Format(time.RFC3339Nano)
}

// lowPriority puts every current thread at the lowest CPU priority and in
// the idle I/O class; threads created later inherit both.
func lowPriority() {
	entries, _ := os.ReadDir("/proc/self/task")
	for _, entry := range entries {
		if thread, err := strconv.Atoi(entry.Name()); err == nil {
			syscall.Setpriority(syscall.PRIO_PROCESS, thread, 19)
			const ioprioWhoProcess, ioprioClassIdle = 1, 3 << 13
			syscall.Syscall(syscall.SYS_IOPRIO_SET, ioprioWhoProcess, uintptr(thread), ioprioClassIdle)
		}
	}
}

func run(args []string) {
	lowPriority()
	flags := flag.NewFlagSet("run", flag.ExitOnError)
	cfg := Config{}
	flags.StringVar(&cfg.IntentPath, "intent", "", "the run owner's intent file")
	flags.StringVar(&cfg.LiveRoot, "live-root", "", "the director's --live-root")
	flags.StringVar(&cfg.StatusURL, "status", "http://127.0.0.1:8790/api/status", "the director's loopback status URL")
	flags.StringVar(&cfg.IngestURL, "ingest", "", "the relay's HTTPS ingest base URL")
	tokenFile := flags.String("token-file", "", "file holding the publication token, readable by its owner only")
	flags.IntVar(&cfg.MaxBacklog, "max-backlog", 6, "segments a view may fall behind before it is dropped")
	megabits := flags.Float64("max-view-mbps", 6, "drop a view whose segments exceed this bitrate; 0 disables")
	flags.DurationVar(&cfg.Rejoin, "rejoin", 30*time.Second, "how long a dropped view stays out")
	slateDirectory := flags.String("slate", "", "directory of the pre-encoded slate sent in place of a view that may not be shown")
	flags.StringVar(&cfg.RunStatePath, "run-state", "", "file kept to one line: whether the run is live, offline or ended, and why")
	var rotations rotationFlag
	flags.Var(&rotations, "rotation", "source=Name,Name,...: a source that cycles through these characters (repeatable)")
	flags.Parse(args)
	cfg.Rotations = rotations
	if *slateDirectory != "" {
		slate, err := LoadSlate(*slateDirectory)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		cfg.Slate = slate
	}
	cfg.MaxViewBitrate = *megabits * 1e6
	if cfg.IntentPath == "" || cfg.LiveRoot == "" || cfg.IngestURL == "" || *tokenFile == "" {
		usage()
	}
	token, info, err := readRegular(*tokenFile, 4096)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintln(os.Stderr, "--token-file must be a regular file readable by its owner only")
		os.Exit(1)
	}
	cfg.Token = strings.TrimSpace(string(token))
	cfg.Log = func(format string, a ...any) {
		fmt.Fprintf(os.Stderr, time.Now().Format("15:04:05 ")+format+"\n", a...)
	}
	publisher, err := NewPublisher(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				cfg.Log("%s", publisher.Report())
			}
		}
	}()
	publisher.Run(ctx)
}

// rotationFlag collects --rotation source=Name,Name values.
type rotationFlag map[string][]string

func (r *rotationFlag) String() string { return fmt.Sprint(map[string][]string(*r)) }

func (r *rotationFlag) Set(value string) error {
	source, names, ok := strings.Cut(value, "=")
	source = strings.ToLower(strings.TrimSpace(source))
	if !ok || source == "" {
		return errors.New("--rotation must be source=Name,Name,...")
	}
	var members []string
	for _, name := range strings.Split(names, ",") {
		if name = strings.TrimSpace(name); name != "" {
			members = append(members, name)
		}
	}
	if len(members) == 0 {
		return errors.New("--rotation needs at least one character name")
	}
	if *r == nil {
		*r = rotationFlag{}
	}
	(*r)[source] = members
	return nil
}
