package policyact

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"

	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// Policy decides one body's actions. New is called once per connection, so a
// policy may keep per-body state in the function it returns. Returning nil
// abstains for that tick.
type Policy struct {
	Source string
	New    func(Hello) func(Obs) *policyrecord.Action
}

// Serve is the reference policy server: it answers every observation on every
// connection with the policy's action. It returns when the listener closes.
// A real network server speaks the same lines in any language.
func Serve(listener net.Listener, policy Policy) error {
	if policy.Source == "" || policy.New == nil {
		return errors.New("policy needs a source label and a constructor")
	}
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer conn.Close()
			_ = serveConn(conn, policy)
		}()
	}
}

func serveConn(conn net.Conn, policy Policy) error {
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64<<10), maxLineBytes)
	out := json.NewEncoder(conn)
	var decide func(Obs) *policyrecord.Action
	for scanner.Scan() {
		var head struct {
			T string `json:"t"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &head); err != nil {
			return err
		}
		switch head.T {
		case "hello":
			var hello Hello
			if err := json.Unmarshal(scanner.Bytes(), &hello); err != nil {
				return err
			}
			if hello.Protocol != Protocol {
				return fmt.Errorf("unknown protocol %q", hello.Protocol)
			}
			decide = policy.New(hello)
			if err := out.Encode(Ready{T: "ready", Source: policy.Source}); err != nil {
				return err
			}
		case "obs":
			if decide == nil {
				return errors.New("observation before hello")
			}
			var observation Obs
			if err := json.Unmarshal(scanner.Bytes(), &observation); err != nil {
				return err
			}
			if err := out.Encode(Act{T: "act", Tick: observation.Tick, Act: decide(observation)}); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

// Listen opens a listener for an address in the form SplitAddress accepts.
func Listen(address string) (net.Listener, error) {
	network, target, err := SplitAddress(address)
	if err != nil {
		return nil, err
	}
	return net.Listen(network, target)
}
