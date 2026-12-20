package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
)

const ownerFile = "source.json"

var errOwner = errors.New("observation release withheld; reconcile owner, party and session")

// The trusted local owner supplies the approved party and, separately, a
// fresh observation. Neither object is accepted over the viewer connection.
type approvedParty struct {
	Group   string   `json:"group"`
	Members []string `json:"members"`
}
type partyProof struct {
	Challenge string   `json:"challenge"`
	Session   string   `json:"session"`
	Group     string   `json:"group"`
	Leader    string   `json:"leader"`
	Members   []string `json:"members"`
}

func (a approvedParty) matches(p partyProof, challenge, session, leader string) bool {
	group, err := strconv.ParseUint(a.Group, 10, 64)
	if err != nil || group == 0 || strconv.FormatUint(group, 10) != a.Group || p.Group != a.Group || p.Challenge != challenge || p.Session != session || p.Leader != leader || len(a.Members) != 5 || len(p.Members) != 5 {
		return false
	}
	expected := map[string]bool{}
	for _, m := range a.Members {
		id, err := strconv.ParseUint(m, 10, 48)
		if err != nil || id == 0 || strconv.FormatUint(id, 10) != m || expected[m] {
			return false
		}
		expected[m] = true
	}
	if !expected[leader] {
		return false
	}
	for _, m := range p.Members {
		if !expected[m] {
			return false
		}
		delete(expected, m)
	}
	return len(expected) == 0
}

func (a approvedParty) visible(s observationScene) bool {
	seen := map[string]bool{strconv.FormatUint(s.Self.GUID, 10): true}
	for _, p := range s.NearbyPlayers {
		seen[strconv.FormatUint(p.GUID, 10)] = true
	}
	for _, m := range a.Members {
		if !seen[m] {
			return false
		}
	}
	return true
}

// One pass only. The two reads straddle a fresh owner check, with no
// clock-based retry or inferred successor. observe brackets each snapshot.
func confirmParty(in *observationInput) error {
	lines := bufio.NewScanner(os.Stdin)
	var a approvedParty
	if !lines.Scan() || jsonv2.Unmarshal(lines.Bytes(), &a, jsonv2.RejectUnknownMembers(true)) != nil {
		return errOwner
	}
	ctx := context.Background()
	first, err := in.observe(ctx, "buddy-world.snapshot")
	if err != nil {
		return errOwner
	}
	nonce := rand.Text()
	fmt.Println(nonce)
	var proof partyProof
	if !lines.Scan() || jsonv2.Unmarshal(lines.Bytes(), &proof, jsonv2.RejectUnknownMembers(true)) != nil ||
		!a.matches(proof, nonce, in.source.session, strconv.FormatUint(in.source.character.GUID, 10)) {
		return errOwner
	}
	second, err := in.observe(ctx, "buddy-world.snapshot")
	if err != nil || !a.visible(first.(observationScene)) || !a.visible(second.(observationScene)) || first.(observationScene).Self.MapID != second.(observationScene).Self.MapID {
		return errOwner
	}
	x, err := json.Marshal(first)
	if err != nil {
		return errOwner
	}
	y, err := json.Marshal(second)
	if err != nil || bytes.Equal(x, y) {
		return errOwner
	}
	return nil
}

// Caller holds the directory lock. Never replace a stale or foreign file.
func publishOwner(data []byte) (func(), error) {
	tmp, err := os.CreateTemp(".", ".pending-*")
	if err != nil {
		return nil, errOwner
	}
	defer tmp.Close()
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil || tmp.Sync() != nil {
		return nil, errOwner
	}
	info, err := tmp.Stat()
	if err != nil || info.Mode() != 0600 || os.Link(tmp.Name(), ownerFile) != nil {
		return nil, errOwner
	}
	withdraw := func() {
		cur, err := os.Lstat(ownerFile)
		if err != nil || !os.SameFile(info, cur) || os.Remove(ownerFile) != nil {
			log.Print("owner release requires manual reconciliation")
		}
	}
	if os.Remove(tmp.Name()) != nil {
		withdraw()
		return nil, errOwner
	}
	cur, err := os.Lstat(ownerFile)
	if err != nil || !os.SameFile(info, cur) || cur.Sys().(*syscall.Stat_t).Nlink != 1 {
		withdraw()
		return nil, errOwner
	}
	got, err := os.ReadFile(ownerFile)
	if err != nil || !bytes.Equal(got, data) {
		withdraw()
		return nil, errOwner
	}
	return withdraw, nil
}

func serveOwnerRelease(in *observationInput) error {
	dir, err := os.Open(".")
	if err != nil {
		return errOwner
	}
	defer dir.Close()
	st, err := dir.Stat()
	if err != nil || st.Mode() != os.ModeDir|0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) || syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return errOwner
	}
	if _, err := os.Lstat(ownerFile); !os.IsNotExist(err) {
		return errOwner
	}
	if err := confirmParty(in); err != nil {
		return err
	}
	listener, err := listenLocal(0)
	if err != nil {
		return errOwner
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	if _, err := in.identity(context.Background()); err != nil {
		return errOwner
	}
	data, err := json.Marshal(map[string]any{"port": port, "session": in.source.session, "body": strconv.FormatUint(in.source.character.GUID, 10)})
	if err != nil {
		return errOwner
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	withdraw, err := publishOwner(data)
	if err != nil {
		return err
	}
	in.onEnd = withdraw
	// A terminal filter retains its lock until the owner stops it. The file
	// disappears immediately. A hard crash leaves a blocker for manual review.
	go func() { <-ctx.Done(); listener.Close() }()
	err = http.Serve(listener, in)
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.ended {
		in.end("listener stopped")
	}
	if ctx.Err() == nil && err != nil {
		return errOwner
	}
	return nil
}
