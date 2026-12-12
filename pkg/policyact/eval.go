package policyact

import (
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// Evaluation compares a policy's answers with the actions recorded in rows.
type Evaluation struct {
	Source      string
	Rows        uint64
	Answered    uint64
	Abstained   uint64
	Unanswered  uint64 // no reply within the wait
	SameButton  uint64
	SameAction  uint64 // button and target
	Pressed     uint64 // rows whose recorded button is not "none"
	SamePressed uint64 // of those, rows where button and target agree
	MsMedian    int64
	MsMax       int64
}

// Evaluate replays every recorded row under root to the policy at address, in
// order and one episode per connection, and counts how often its action
// equals the recorded one. It measures agreement with the recorded policy,
// not how well the policy would play.
func Evaluate(root, address string, wait time.Duration) (*Evaluation, error) {
	episodes, err := policyrecord.Episodes(root)
	if err != nil {
		return nil, err
	}
	result := &Evaluation{}
	var latencies []int64
	for _, dir := range episodes {
		client, err := Connect(address, Hello{SchemaVersion: policyrecord.SchemaVersion, Game: policyrecord.GameWotLK, Mode: ModeShadow,
			DeadlineMs: int(wait / time.Millisecond)}, nil, nil)
		if err != nil {
			return nil, err
		}
		for deadline := time.Now().Add(5 * time.Second); client.Source() == ""; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				client.Close()
				return nil, fmt.Errorf("no policy answered at %s", address)
			}
		}
		result.Source = client.Source()
		_, err = policyrecord.ReadEpisode(dir, func(_ int, record map[string]any) error {
			if record["t"] != "row" {
				return nil
			}
			encoded, err := json.Marshal(record["obs"])
			if err != nil {
				return err
			}
			observation := &policyrecord.Observation{}
			if err = json.Unmarshal(encoded, observation); err != nil {
				return err
			}
			result.Rows++
			recorded, _ := record["act"].(map[string]any)
			want := policyrecord.ActionKey(recorded)
			pressed := want[0] != "none"
			if pressed {
				result.Pressed++
			}
			reply, ok := client.Ask(Obs{Episode: dir, Tick: observation.Tick, Obs: observation}, wait)
			switch {
			case !ok || reply.Invalid != "":
				result.Unanswered++
				return nil
			case reply.Act.Act == nil:
				result.Abstained++
				return nil
			}
			result.Answered++
			latencies = append(latencies, reply.Latency.Milliseconds())
			observation.Normalize(reply.Act.Act)
			encoded, _ = json.Marshal(reply.Act.Act)
			answer := map[string]any{}
			_ = json.Unmarshal(encoded, &answer)
			got := policyrecord.ActionKey(answer)
			if got[0] == want[0] {
				result.SameButton++
			}
			if got == want {
				result.SameAction++
				if pressed {
					result.SamePressed++
				}
			}
			return nil
		})
		client.Close()
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	if len(latencies) != 0 {
		result.MsMedian, result.MsMax = latencies[len(latencies)/2], latencies[len(latencies)-1]
	}
	return result, nil
}

func (e *Evaluation) Print(w io.Writer) {
	share := func(n, total uint64) float64 {
		if total == 0 {
			return 0
		}
		return 100 * float64(n) / float64(total)
	}
	fmt.Fprintf(w, "policy %s  rows %d  answered %d  abstained %d  unanswered %d\n", e.Source, e.Rows, e.Answered, e.Abstained, e.Unanswered)
	fmt.Fprintf(w, "same button %.1f%%  same button and target %.1f%% (of answered rows)\n", share(e.SameButton, e.Answered), share(e.SameAction, e.Answered))
	fmt.Fprintf(w, "rows where the recorded policy pressed something %d: same button and target %.1f%%\n", e.Pressed, share(e.SamePressed, e.Pressed))
	fmt.Fprintf(w, "latency ms: median %d, max %d\n", e.MsMedian, e.MsMax)
}
