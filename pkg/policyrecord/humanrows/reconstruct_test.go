package humanrows

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// testdata/observer-slice.ndjson.gz is the first 1200 lines of a real live
// observer capture: the packets companion 92 received in a dungeon. Player 91
// was fighting in its view. (In that run 91 was itself a scripted tank; the
// reconstruction is the same for any player the observer can see, and the
// default "human" label is what a capture of Joel's own character gets.)
const slice = "testdata/observer-slice.ndjson.gz"

func TestPlayersListsSubjectsOfARealCapture(t *testing.T) {
	players, err := Players(slice)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uint64]PlayerInfo{}
	for _, p := range players {
		seen[p.GUID] = p
	}
	if !seen[92].Observer || seen[91].Moves == 0 || seen[91].Casts == 0 || seen[91].Observer {
		t.Fatalf("players %+v", players)
	}
}

// A real capture replays into aligned rows with the chosen player as the
// body: every tick it was in view is a row, its casts and attacks are presses
// with the server's outcome, its movement keys are exact, and everything the
// observer could not see is marked rather than guessed.
func TestReconstructReplaysARealCaptureIntoRows(t *testing.T) {
	root := t.TempDir()
	result, err := Reconstruct(slice, Options{Subject: 91, Record: policyrecord.Options{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Observer != 92 || result.Rows < 200 || result.Presses == 0 || result.Episodes == 0 {
		t.Fatalf("result %+v", result)
	}
	report, err := policyrecord.Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Problems) != 0 || report.Truncated != 0 {
		t.Fatalf("problems %v truncated %d", report.Problems, report.Truncated)
	}
	if report.Rows != result.Rows || report.BySource["human"] != report.Rows || report.Presses != result.Presses || report.Unsettled != 0 {
		t.Fatalf("rows %d by source %v presses %d unsettled %d", report.Rows, report.BySource, report.Presses, report.Unsettled)
	}
	if report.Buttons["spell"] == 0 || report.Buttons["none"] == 0 || report.Outcomes["accepted"] == 0 {
		t.Fatalf("buttons %v outcomes %v", report.Buttons, report.Outcomes)
	}
	// Keys are observed exactly; intents, cooldowns and the cast bar of a
	// press the server refused are not, and stay unknown.
	if report.KeysKnown != report.Rows || report.Intents["(none)"] != report.Rows || report.Coverage["self.gcd_remaining_ms"] != 0 ||
		report.Coverage["self.pos"] != report.Rows || report.Coverage["self.hp"] != report.Rows || report.Coverage["known.units_complete"] != 0 {
		t.Fatalf("keys %d intents %v coverage %v", report.KeysKnown, report.Intents, report.Coverage)
	}
	if report.TickMsMedian != 250 || report.Gaps == 0 {
		t.Fatalf("tick %d gaps %d", report.TickMsMedian, report.Gaps)
	}

	// Rows say whose eyes they come through, and a spell press names both its
	// episode slot and its spell ID.
	episodes, _ := policyrecord.Episodes(root)
	var press, moving, after map[string]any
	for _, episode := range episodes {
		if _, err := policyrecord.ReadEpisode(episode, func(_ int, record map[string]any) error {
			if record["t"] != "row" {
				return nil
			}
			if moving != nil && after == nil {
				after = record
			}
			act := record["act"].(map[string]any)
			if button := act["button"].(map[string]any); button["kind"] == "spell" && press == nil {
				press = record
			}
			held, _ := record["obs"].(map[string]any)["self"].(map[string]any)["keys"].(map[string]any)
			if keys, _ := act["move"].(map[string]any)["keys"].(map[string]any); keys != nil && keys["fwd"] == float64(1) && held["fwd"] == float64(0) && moving == nil {
				moving = record
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if press == nil || moving == nil || after == nil {
		t.Fatal("no spell press or forward-key row in the slice")
	}
	observation := press["obs"].(map[string]any)
	known := observation["known"].(map[string]any)
	button := press["act"].(map[string]any)["button"].(map[string]any)
	if known["viewpoint"] != "observer" || known["spellbook"] != "partial" || known["observer_dist"] == nil ||
		button["slot"] == nil || button["id"] == float64(0) || press["action_id"] == nil || press["source"] != "human" {
		t.Fatalf("press row %v", press)
	}
	// Ordering: the row in which the forward key goes down still observes a
	// standing body; the movement appears in the next row's observation. An
	// action's effect never sits in the observation it is paired with.
	before, next := moving["obs"].(map[string]any)["self"].(map[string]any), after["obs"].(map[string]any)["self"].(map[string]any)
	if before["moving"] != false || next["moving"] != true || next["keys"].(map[string]any)["fwd"] != float64(1) ||
		after["tick"].(float64) != moving["tick"].(float64)+1 {
		t.Fatalf("key press row %v then %v", before, next)
	}
	if estimated, _ := press["estimated"].([]any); len(estimated) != 1 || estimated[0] != "act.button" {
		t.Fatalf("row-level estimate marker %v", press["estimated"])
	}
}

// Optional: replay every capture in a directory (for example a run's
// captures folder) and require clean alignment for each.
func TestReconstructWholeCaptureDirectory(t *testing.T) {
	dir := os.Getenv("POLICYREC_CAPTURE_DIR")
	if dir == "" {
		t.Skip("POLICYREC_CAPTURE_DIR not set")
	}
	captures, _ := filepath.Glob(filepath.Join(dir, "*.ndjson"))
	for _, capture := range captures {
		players, err := Players(capture)
		if err != nil {
			t.Fatal(capture, err)
		}
		for _, p := range players {
			if p.Observer || p.Moves == 0 {
				continue
			}
			root := t.TempDir()
			if _, err := Reconstruct(capture, Options{Subject: p.GUID, Record: policyrecord.Options{Root: root}}); err != nil {
				t.Fatal(capture, p.GUID, err)
			}
			if report, err := policyrecord.Validate(root); err == nil && len(report.Problems) != 0 {
				t.Fatal(capture, p.GUID, report.Problems)
			}
		}
	}
}
