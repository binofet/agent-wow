package policyact

import (
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"github.com/agent-wow/agent-wow/pkg/policyrecord/humanrows"
)

func serve(t *testing.T, policy Policy) string {
	t.Helper()
	address := "unix:" + filepath.Join(t.TempDir(), "act.sock")
	listener, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() { _ = Serve(listener, policy) }()
	return address
}

func connected(t *testing.T, c *Client) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); c.Source() == ""; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("policy never became ready")
		}
	}
}

func TestClientAsksWaitsAndNeverBlocksOnASlowPolicy(t *testing.T) {
	slot := 2
	var slow sync.WaitGroup
	slow.Add(1)
	address := serve(t, Policy{Source: "nn:test", New: func(hello Hello) func(Obs) *policyrecord.Action {
		if hello.BodyGUID != "4" || hello.Mode != ModeControl || hello.Protocol != Protocol {
			t.Errorf("hello %+v", hello)
		}
		return func(o Obs) *policyrecord.Action {
			switch o.Tick {
			case 2:
				return nil // abstain
			case 3:
				slow.Wait()
			}
			return &policyrecord.Action{Button: policyrecord.Button{Kind: "attack"}, Target: policyrecord.Target{Kind: "unit", Slot: &slot}}
		}
	}})
	late := make(chan Reply, 4)
	client, err := Connect(address, Hello{BodyGUID: "4", Mode: ModeControl}, func(r Reply) { late <- r }, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	// Before the policy is ready a tick gets no answer and does not wait.
	connected(t, client)
	observation := &policyrecord.Observation{Tick: 1}
	reply, ok := client.Ask(Obs{Tick: 1, Obs: observation}, time.Second)
	if !ok || reply.Source != "nn:test" || reply.Act.Act == nil || reply.Act.Act.Button.Kind != "attack" || *reply.Act.Act.Target.Slot != 2 || reply.Late {
		t.Fatalf("reply %+v ok %v", reply, ok)
	}
	if reply, ok = client.Ask(Obs{Tick: 2, Obs: observation}, time.Second); !ok || reply.Act.Act != nil {
		t.Fatalf("abstain %+v ok %v", reply, ok)
	}
	// A policy that misses the deadline costs the tick only the deadline, and
	// its answer arrives later marked late with its tick.
	started := time.Now()
	if _, ok = client.Ask(Obs{Tick: 3, Obs: observation}, 30*time.Millisecond); ok || time.Since(started) > time.Second {
		t.Fatal("slow policy was awaited", ok, time.Since(started))
	}
	slow.Done()
	select {
	case reply = <-late:
		if !reply.Late || reply.Tick != 3 || reply.Latency < 30*time.Millisecond {
			t.Fatalf("late reply %+v", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("late reply never delivered")
	}
	// Shadow use: Send does not wait and the reply comes to the callback.
	if !client.Send(Obs{Tick: 4, Obs: observation}) {
		t.Fatal("send to a connected policy failed")
	}
	select {
	case reply = <-late:
		if reply.Tick != 4 || reply.Act.Act == nil {
			t.Fatalf("shadow reply %+v", reply)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shadow reply never delivered")
	}
}

func TestClientWithoutAPolicyAnswersNothingAndReconnects(t *testing.T) {
	address := "unix:" + filepath.Join(t.TempDir(), "absent.sock")
	client, err := Connect(address, Hello{BodyGUID: "4"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	started := time.Now()
	if _, ok := client.Ask(Obs{Tick: 1, Obs: &policyrecord.Observation{}}, time.Second); ok || time.Since(started) > 500*time.Millisecond {
		t.Fatal("absent policy answered or was awaited", ok, time.Since(started))
	}
	// The policy process starts afterwards; the client finds it by itself.
	listener, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() { _ = Serve(listener, Idle()) }()
	connected(t, client)
	if reply, ok := client.Ask(Obs{Tick: 2, Obs: &policyrecord.Observation{Tick: 2}}, time.Second); !ok || reply.Source != "ref:idle" {
		t.Fatalf("after reconnect %+v %v", reply, ok)
	}
	for _, bad := range []string{"", "no-port", "unix"} {
		if _, err := Connect(bad, Hello{}, nil, nil); err == nil {
			t.Fatalf("address %q accepted", bad)
		}
	}
}

// A policy that answers with something that is not an action is reported for
// its tick; the connection survives for the next tick.
func TestClientReportsAnUnusableAction(t *testing.T) {
	address := "unix:" + filepath.Join(t.TempDir(), "bad.sock")
	listener, err := Listen(address)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		buffer := make([]byte, 1<<16)
		_, _ = conn.Read(buffer)
		_, _ = conn.Write([]byte(`{"t":"ready","source":"nn:bad"}` + "\n"))
		_, _ = conn.Read(buffer)
		_, _ = conn.Write([]byte(`{"t":"act","tick":1,"act":{"button":"fireball"}}` + "\n"))
		_, _ = conn.Read(buffer)
		_, _ = conn.Write([]byte(`{"t":"act","tick":2,"act":{"button":{"kind":"none"},"target":{"kind":"keep"},"move":{}}}` + "\n"))
		_, _ = conn.Read(buffer)
	}()
	client, err := Connect(address, Hello{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	connected(t, client)
	reply, ok := client.Ask(Obs{Tick: 1, Obs: &policyrecord.Observation{Tick: 1}}, time.Second)
	if !ok || reply.Invalid == "" || reply.Act.Act != nil || reply.Tick != 1 {
		t.Fatalf("unusable action %+v %v", reply, ok)
	}
	if reply, ok = client.Ask(Obs{Tick: 2, Obs: &policyrecord.Observation{Tick: 2}}, time.Second); !ok || reply.Invalid != "" || reply.Act.Act == nil {
		t.Fatalf("next tick %+v %v", reply, ok)
	}
}

// The reference server runs against recorded rows: rows rebuilt from a real
// capture slice are replayed to it over the socket, in order, and its answers
// are compared with what the recorded policy did.
func TestReferencePoliciesAgainstRecordedRows(t *testing.T) {
	root := t.TempDir()
	rebuilt, err := humanrows.Reconstruct(filepath.Join("..", "policyrecord", "humanrows", "testdata", "observer-slice.ndjson.gz"),
		humanrows.Options{Subject: 91, Record: policyrecord.Options{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	report, err := policyrecord.Validate(root)
	if err != nil {
		t.Fatal(err)
	}
	idle, err := Evaluate(root, serve(t, Idle()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	idle.Print(&text)
	t.Log(text.String())
	// Idle answers every row, and agrees exactly where the recording shows
	// no press and no target change.
	if idle.Rows != rebuilt.Rows || idle.Rows == 0 || idle.Answered != idle.Rows || idle.Source != "ref:idle" ||
		idle.SameButton != report.Buttons["none"] || idle.Pressed != idle.Rows-report.Buttons["none"] || idle.SamePressed != 0 {
		t.Fatalf("idle %+v against buttons %v", idle, report.Buttons)
	}
	repeat, err := Evaluate(root, serve(t, RepeatLast()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	text.Reset()
	repeat.Print(&text)
	t.Log(text.String())
	if repeat.Answered != repeat.Rows || repeat.Source != "ref:repeat-last" {
		t.Fatalf("repeat-last %+v", repeat)
	}
	if _, ok := Named("idle"); !ok {
		t.Fatal("idle is not a named reference policy")
	}
	if _, ok := Named("fireball"); ok {
		t.Fatal("unknown reference policy accepted")
	}
	// A TCP loopback address works the same way.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() { _ = Serve(listener, Idle()) }()
	if tcp, err := Evaluate(root, listener.Addr().String(), 2*time.Second); err != nil || tcp.Answered != idle.Rows {
		t.Fatal(tcp, err)
	}
}

// The three-way split (spell / aux / none / other recorded rows) must be
// internally consistent: the buckets partition Rows, the answered buckets
// partition Answered, and each bucket's agreement count is bounded by its
// answered count.
func TestEvaluationKindSplitInvariants(t *testing.T) {
	root := t.TempDir()
	rebuilt, err := humanrows.Reconstruct(filepath.Join("..", "policyrecord", "humanrows", "testdata", "observer-slice.ndjson.gz"),
		humanrows.Options{Subject: 91, Record: policyrecord.Options{Root: root}})
	if err != nil {
		t.Fatal(err)
	}
	idle, err := Evaluate(root, serve(t, Idle()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	checkSplits := func(e *Evaluation, label string) {
		t.Helper()
		if e.SpellRows+e.AuxRows+e.NoneRows+e.OtherRows != e.Rows {
			t.Fatalf("%s: kind rows %d+%d+%d+%d != rows %d", label, e.SpellRows, e.AuxRows, e.NoneRows, e.OtherRows, e.Rows)
		}
		if e.SpellAnswered+e.AuxAnswered+e.NoneAnswered+e.OtherAnswered != e.Answered {
			t.Fatalf("%s: answered buckets %d+%d+%d+%d != answered %d", label, e.SpellAnswered, e.AuxAnswered, e.NoneAnswered, e.OtherAnswered, e.Answered)
		}
		for _, b := range []struct{ same, answered uint64 }{
			{e.SpellSame, e.SpellAnswered}, {e.AuxSame, e.AuxAnswered},
			{e.NoneSame, e.NoneAnswered}, {e.OtherSame, e.OtherAnswered},
		} {
			if b.same > b.answered {
				t.Fatalf("%s: bucket same %d > answered %d", label, b.same, b.answered)
			}
		}
		if e.SpellSame+e.AuxSame+e.NoneSame+e.OtherSame != e.SameAction {
			t.Fatalf("%s: bucket same sum %d != SameAction %d", label, e.SpellSame+e.AuxSame+e.NoneSame+e.OtherSame, e.SameAction)
		}
	}
	checkSplits(idle, "idle")
	if rebuilt.Rows == 0 {
		t.Fatal("no rows reconstructed")
	}
	// Idle answers every row with a "none" press, so only rows the recording
	// also left idle can agree; every answered row lands in some bucket.
	if idle.Answered != idle.Rows {
		t.Fatalf("idle answered %d of %d", idle.Answered, idle.Rows)
	}
}
