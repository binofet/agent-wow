package policyact

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"time"
)

// Reply is one answer as the harness received it.
type Reply struct {
	Act
	Source  string
	Latency time.Duration
	// Late is set when nobody was waiting for this tick any more.
	Late bool
	// Invalid holds the reason a line could not be used as an action.
	Invalid string
}

// Client is the harness side. No method blocks on the network for longer
// than the write deadline, and a missing or slow policy never fails a tick.
type Client struct {
	address string
	hello   Hello
	onReply func(Reply) // replies nobody awaited (shadow mode, or late)
	logf    func(string, ...any)

	mu      sync.Mutex
	conn    net.Conn
	source  string
	sent    map[uint64]time.Time
	waiting map[uint64]chan Reply
	closed  bool
	done    chan struct{}
}

const (
	writeDeadline = 20 * time.Millisecond
	redialEvery   = time.Second
	maxLineBytes  = 4 << 20
)

// SplitAddress accepts unix:/path, tcp:host:port and host:port.
func SplitAddress(address string) (network, target string, err error) {
	switch {
	case strings.HasPrefix(address, "unix:"):
		return "unix", strings.TrimPrefix(address, "unix:"), nil
	case strings.HasPrefix(address, "tcp:"):
		address = strings.TrimPrefix(address, "tcp:")
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return "", "", errors.New("policy act address must be unix:/path or host:port")
	}
	return "tcp", address, nil
}

// Connect starts a client that dials in the background and redials after a
// failure. onReply receives every reply that no Await call consumed.
func Connect(address string, hello Hello, onReply func(Reply), logf func(string, ...any)) (*Client, error) {
	if _, _, err := SplitAddress(address); err != nil {
		return nil, err
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	hello.T, hello.Protocol = "hello", Protocol
	c := &Client{address: address, hello: hello, onReply: onReply, logf: logf,
		sent: map[uint64]time.Time{}, waiting: map[uint64]chan Reply{}, done: make(chan struct{})}
	go c.run()
	return c, nil
}

func (c *Client) run() {
	network, target, _ := SplitAddress(c.address)
	for {
		conn, err := net.DialTimeout(network, target, redialEvery)
		if err == nil {
			err = c.serve(conn)
			conn.Close()
		}
		c.mu.Lock()
		c.conn, c.source = nil, ""
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return
		}
		if err != nil {
			c.logf("policy act connection: %v", err)
		}
		select {
		case <-c.done:
			return
		case <-time.After(redialEvery):
		}
	}
}

func (c *Client) serve(conn net.Conn) error {
	line, err := json.Marshal(c.hello)
	if err != nil {
		return err
	}
	conn.SetWriteDeadline(time.Now().Add(redialEvery))
	if _, err = conn.Write(append(line, '\n')); err != nil {
		return err
	}
	scanner := bufio.NewScanner(conn)
	scanner.Buffer(make([]byte, 64<<10), maxLineBytes)
	for scanner.Scan() {
		var head struct {
			T      string `json:"t"`
			Source string `json:"source"`
		}
		if json.Unmarshal(scanner.Bytes(), &head) != nil {
			return errors.New("policy sent a line that is not JSON")
		}
		switch head.T {
		case "ready":
			if head.Source == "" {
				return errors.New("policy ready message names no source")
			}
			c.mu.Lock()
			c.conn, c.source = conn, head.Source
			c.mu.Unlock()
			c.logf("policy act connected: %s", head.Source)
		case "act":
			c.deliver(scanner.Bytes())
		}
	}
	return scanner.Err()
}

func (c *Client) deliver(line []byte) {
	reply := Reply{}
	if err := json.Unmarshal(line, &reply.Act); err != nil {
		// The tick is still needed to place the failure.
		var tick struct {
			Tick uint64 `json:"tick"`
		}
		_ = json.Unmarshal(line, &tick)
		reply.Tick, reply.Act.Act, reply.Invalid = tick.Tick, nil, err.Error()
	}
	c.mu.Lock()
	reply.Source = c.source
	if at, ok := c.sent[reply.Tick]; ok {
		reply.Latency = time.Since(at)
		delete(c.sent, reply.Tick)
	}
	waiter := c.waiting[reply.Tick]
	delete(c.waiting, reply.Tick)
	c.mu.Unlock()
	if waiter != nil {
		waiter <- reply
		return
	}
	reply.Late = true
	if c.onReply != nil {
		c.onReply(reply)
	}
}

// Source is the connected policy's label, or "" while disconnected.
func (c *Client) Source() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.source
}

// Send writes one observation. It reports false when no policy is connected
// or the write did not complete at once; the tick goes on either way.
func (c *Client) Send(observation Obs) bool {
	observation.T = "obs"
	line, err := json.Marshal(observation)
	if err != nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return false
	}
	c.conn.SetWriteDeadline(time.Now().Add(writeDeadline))
	if _, err = c.conn.Write(append(line, '\n')); err != nil {
		c.conn.Close() // the reader ends and run redials
		c.conn, c.source = nil, ""
		return false
	}
	c.sent[observation.Tick] = time.Now()
	for tick := range c.sent {
		if tick+64 < observation.Tick {
			delete(c.sent, tick)
		}
	}
	return true
}

// Ask sends one observation and waits up to wait for its action. ok is false
// when nothing usable arrived in time; a reply that arrives afterwards goes
// to onReply marked Late.
func (c *Client) Ask(observation Obs, wait time.Duration) (Reply, bool) {
	waiter := make(chan Reply, 1)
	c.mu.Lock()
	c.waiting[observation.Tick] = waiter
	c.mu.Unlock()
	abandon := func() {
		c.mu.Lock()
		delete(c.waiting, observation.Tick)
		c.mu.Unlock()
	}
	if !c.Send(observation) {
		abandon()
		return Reply{}, false
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case reply := <-waiter:
		return reply, true
	case <-timer.C:
		abandon()
		// A reply that raced the timer is not lost.
		select {
		case reply := <-waiter:
			return reply, true
		default:
		}
		return Reply{}, false
	}
}

// Close ends the client. It is safe to call more than once.
func (c *Client) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed = true
	close(c.done)
	if c.conn != nil {
		c.conn.Close()
	}
}
