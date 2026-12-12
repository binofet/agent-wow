// policyrec reads and produces policy training recordings
// (docs/policy-interface.md).
//
//	policyrec validate <dir>                     check a recording and print its summary
//	policyrec players <capture.ndjson>           list the players seen in an observer capture
//	policyrec reconstruct --capture <file> --subject <guid|name> --out <dir> [--source human]
//	                                             rebuild one player's rows from an observer capture
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"github.com/agent-wow/agent-wow/pkg/policyrecord/humanrows"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "policyrec:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: policyrec validate|players|reconstruct ...")
	}
	switch args[0] {
	case "validate":
		if len(args) != 2 {
			return fmt.Errorf("usage: policyrec validate <dir>")
		}
		report, err := policyrecord.Validate(args[1])
		if err != nil {
			return err
		}
		report.Print(os.Stdout)
		if len(report.Problems) != 0 {
			return fmt.Errorf("%d alignment problem(s)", len(report.Problems))
		}
		return nil
	case "players":
		if len(args) != 2 {
			return fmt.Errorf("usage: policyrec players <capture.ndjson>")
		}
		players, err := humanrows.Players(args[1])
		if err != nil {
			return err
		}
		fmt.Printf("%-12s %-16s %5s %7s %6s\n", "guid", "name", "class", "moves", "casts")
		for _, p := range players {
			note := ""
			if p.Observer {
				note = "  (observer: the capture's own character)"
			}
			fmt.Printf("%-12d %-16s %5d %7d %6d%s\n", p.GUID, p.Name, p.Class, p.Moves, p.Casts, note)
		}
		return nil
	case "reconstruct":
		flags := flag.NewFlagSet("reconstruct", flag.ContinueOnError)
		capture := flags.String("capture", "", "observer live capture (first segment)")
		subject := flags.String("subject", "", "player GUID or name to reconstruct")
		out := flags.String("out", "", "recordings root directory")
		tick := flags.Int("tick-ms", 250, "tick length in milliseconds")
		maxBytes := flags.Int64("max-bytes", 0, "compressed byte budget (0 uses 2 GiB)")
		view := flags.Float64("view-yards", 100, "list creatures within this distance of the subject")
		source := flags.String("source", "human", "row source label; use lua:<revision> when the subject is a scripted body")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if *capture == "" || *subject == "" || *out == "" {
			return fmt.Errorf("--capture, --subject and --out are required")
		}
		guid, err := strconv.ParseUint(*subject, 10, 64)
		if err != nil {
			players, listErr := humanrows.Players(*capture)
			if listErr != nil {
				return listErr
			}
			for _, p := range players {
				if strings.EqualFold(p.Name, *subject) {
					guid = p.GUID
				}
			}
			if guid == 0 {
				return fmt.Errorf("no player named %q in the capture; run policyrec players", *subject)
			}
		}
		result, err := humanrows.Reconstruct(*capture, humanrows.Options{Subject: guid, TickMs: *tick, Source: *source, ViewYards: *view,
			Record: policyrecord.Options{Root: *out, MaxBytes: *maxBytes}})
		fmt.Printf("subject %d  observer %d  packets %d  episodes %d  rows %d  presses %d  ticks out of view %d\n",
			guid, result.Observer, result.Packets, result.Episodes, result.Rows, result.Presses, result.HiddenTicks)
		return err
	}
	return fmt.Errorf("unknown command %q", args[0])
}
