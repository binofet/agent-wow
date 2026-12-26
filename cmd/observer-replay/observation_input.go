package main

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
)

// observation-input runs beside one source. Only its loopback output belongs
// on an independently provided private transport. It never opens the viewer,
// follows a capture, or selects a replacement source.
func serveObservationInput(args []string) error {
	flags := flag.NewFlagSet("observation-input", flag.ContinueOnError)
	owner := flags.Bool("owner-release", false, "require private owner confirmation and manage source.json in the working directory")
	port := flags.Int("port", 0, "loopback port for the scene-only viewer (default allocated locally)")
	source := flags.Int("source-port", 0, "one local Buddy RPC port")
	session := flags.String("session", "", "exact expected source session")
	guid := flags.Uint64("guid", 0, "expected player GUID")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("observation input does not take positional arguments")
	}
	input, err := newObservationInput(*source, *session, *guid)
	if err != nil {
		return err
	}
	if *owner {
		if *port != 0 {
			return errors.New("owner release requires a fresh allocated port")
		}
		return serveOwnerRelease(input)
	}
	listener, err := listenLocal(*port)
	if err != nil {
		return err
	}
	defer listener.Close()
	if listener.Addr().(*net.TCPAddr).Port == *source {
		return errors.New("viewer port collides with source")
	}
	fmt.Printf("Observation input on local port %d\n", listener.Addr().(*net.TCPAddr).Port)
	return http.Serve(listener, input)
}

type observationInput struct {
	source *liveBuddy
	// Serialize acquisition through delivery for this binding only. Once a
	// source fails, no concurrent response may deliver an earlier frame.
	mu    sync.Mutex
	ended bool
	onEnd func()
}

func newObservationInput(port int, session string, guid uint64) (*observationInput, error) {
	if port < 1 || port > 65535 || guid == 0 || guid>>48 != 0 || strings.TrimSpace(session) != session || session == "" || session == "auto" {
		return nil, errors.New("observation input requires a local source port, exact session and player GUID")
	}
	source := loopbackReader(port, ViewCharacter{GUID: guid})
	source.session = session
	return &observationInput{source: source}, nil
}

// Deliberately independent of liveSnapshot: no legacy private equipment,
// movement history, events, inventory or pass-through JSON. The usual
// viewer accepts public visible items and ordinary snapshot movement alone.
type observationScene struct {
	Self struct {
		liveSelfState
		PositionRevision  uint64  `json:"positionRevision,string,omitempty"`
		UnitFlagsKnown    bool    `json:"unitFlagsKnown,omitempty"`
		UnitFlags         uint32  `json:"unitFlags,omitempty"`
		UnitBytes1        *uint32 `json:"unitBytes1,omitempty"`
		VisiblePartyCount int     `json:"visiblePartyCount,omitempty"`
	} `json:"self"`
	DiscoveryAnchor *liveDiscoveryAnchor `json:"discoveryAnchor,omitempty"`
	NearbyPlayers   []liveObservedUnit   `json:"nearbyPlayers,omitempty"`
	NearbyCreatures []liveObservedUnit   `json:"nearbyCreatures,omitempty"`
}

func (in *observationInput) identity(ctx context.Context) (buddySession, error) {
	id, err := in.source.describe(ctx)
	if err != nil {
		return buddySession{}, err
	}
	if id.SessionID != in.source.session || id.ObservationOnly {
		return buddySession{}, errBuddySessionChanged
	}
	id.ObservationOnly = true
	return id, nil
}

func (in *observationInput) observe(ctx context.Context, method string) (any, error) {
	id, err := in.identity(ctx)
	if err != nil || method == "session.describe" {
		id.Methods = nil
		return id, err
	}
	// World has no session ID. Check the actual body and bracket each
	// snapshot with fresh session reads, including direct snapshot requests.
	var snapshot struct {
		observationScene
		Owner liveObservedUnit
	}
	if err := in.source.read(ctx, "buddy-world.snapshot", &snapshot); err != nil {
		return nil, err
	}
	p := snapshot.Self
	if p.GUID != in.source.character.GUID {
		return nil, errBuddySessionChanged
	}
	if !p.Present || !p.MapKnown || !p.PositionKnown || liveWorldPosition(p.ViewPose) == nil ||
		p.RaceID == 0 || p.RaceID > 255 || p.ClassID == 0 || p.ClassID > 255 {
		return nil, errMissingPose
	}
	var party livePartyNames
	for _, m := range id.Methods {
		if m.Name == "buddy-party.state" {
			party = in.source.readPartyNames(ctx)
			break
		}
	}
	if _, err := in.identity(ctx); err != nil {
		return nil, err
	}
	// Never replace the observed self pose or carry an estimate across reads.
	if !snapshot.DiscoveryAnchor.matches(p.liveSelfState, p.PositionRevision) {
		snapshot.DiscoveryAnchor = nil
		snapshot.Self.PositionRevision = 0
	}
	snapshot.Self.UnitFlags = 0
	if p.UnitFlagsKnown {
		snapshot.Self.UnitFlags = p.UnitFlags & viewerVisualUnitFlags
	}
	// A visible owner is just another player, without a relationship label.
	snapshot.NearbyPlayers = append(snapshot.NearbyPlayers, snapshot.Owner)
	snapshot.NearbyPlayers = slices.DeleteFunc(snapshot.NearbyPlayers, func(u liveObservedUnit) bool {
		return !u.visibleOn(p.MapID, p.GUID, true)
	})
	// PlayerState has no dynamicFlagsKnown observation. Only a creature
	// can supply the qualified dynamic flags used by the scene renderer.
	for i := range snapshot.NearbyPlayers {
		player := &snapshot.NearbyPlayers[i]
		player.DynamicFlags, player.DynamicFlagsKnown = 0, false
	}
	snapshot.NearbyCreatures = slices.DeleteFunc(snapshot.NearbyCreatures, func(u liveObservedUnit) bool {
		return !u.visibleOn(p.MapID, p.GUID, false)
	})
	for i := range snapshot.NearbyCreatures {
		snapshot.NearbyCreatures[i].CharacterName = ""
	}
	snapshot.observationScene.filterParty(id.SessionID, party)
	return snapshot.observationScene, nil
}

func (in *observationInput) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	host, _, err := net.SplitHostPort(r.Host)
	_, origin := r.Header["Origin"]
	_, browser := r.Header["Sec-Fetch-Site"]
	if err != nil || !net.ParseIP(host).IsLoopback() || origin || browser || r.Method != http.MethodPost || r.RequestURI != "/rpc" {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		w.WriteHeader(http.StatusUnsupportedMediaType)
		return
	}
	// Accept only the empty-object, id=1 request emitted by record_view and
	// liveBuddy. Never relay headers, caller IDs, methods, parameters or errors.
	var req struct {
		Version string    `json:"jsonrpc"`
		ID      int       `json:"id"`
		Method  string    `json:"method"`
		Params  *struct{} `json:"params"`
	}
	// Same envelope bound as ordinary requests in pkg/worldrpc/server.go.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || jsonv2.Unmarshal(body, &req, jsonv2.RejectUnknownMembers(true)) != nil ||
		req.Version != "2.0" || req.ID != 1 || req.Params == nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if req.Method != "session.describe" && req.Method != "buddy-world.snapshot" {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"Method not found"}}`)
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.ended {
		reply, reason := in.reply(r.Context(), req.Method)
		if reply != nil {
			if _, err := w.Write(reply); err != nil {
				in.end("delivery")
			}
			return
		}
		in.end(reason)
	}
	_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-32000,"message":"Observation input ended"}}`)
}

func (in *observationInput) end(reason string) {
	in.ended = true
	in.source.client.CloseIdleConnections()
	if in.onEnd != nil {
		in.onEnd()
	}
	log.Printf("observation input ended (%s)", reason)
}

func (in *observationInput) reply(ctx context.Context, method string) ([]byte, string) {
	result, err := in.observe(ctx, method)
	switch {
	case ctx.Err() != nil:
		return nil, "request canceled"
	case errors.Is(err, errBuddySessionChanged):
		return nil, "identity"
	case errors.Is(err, errMissingPose):
		return nil, "pose"
	case err != nil:
		return nil, "source read"
	}
	reply, err := json.Marshal(struct {
		Version string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Result  any    `json:"result"`
	}{"2.0", 1, result})
	if err != nil || len(reply) > maxSnapshotBytes {
		return nil, "encoding or size"
	}
	return reply, ""
}

// Only a current roster containing this exact body may supplement the scene.
// Never forward individual memberships, absent players or the party response.
func (s *observationScene) filterParty(session string, party livePartyNames) {
	s.Self.VisiblePartyCount = 0 // Never accept a count from the world snapshot.
	roster := map[uint64]string{}
	group := party.Group
	countable := false
	if party.SessionID == session && group.Known && group.InGroup && len(group.Members) <= 40 {
		for _, m := range group.Members {
			_, duplicate := roster[m.GUID]
			if m.GUID == 0 || m.GUID>>48 != 0 || duplicate || m.Self != (m.GUID == s.Self.GUID) {
				clear(roster)
				countable = false
				break
			}
			if m.Self && m.Online && group.LeaderGUID == s.Self.GUID {
				countable = true
			}
			roster[m.GUID] = ""
			if m.Online && validCharacterName(m.Name) {
				roster[m.GUID] = m.Name
			}
		}
	}
	if roster[s.Self.GUID] == "" {
		clear(roster)
	}
	resolve := func(guid uint64, name string) string {
		if name == "" {
			return roster[guid]
		}
		if !validCharacterName(name) || (roster[guid] != "" && roster[guid] != name) {
			return ""
		}
		return name
	}
	s.Self.CharacterName = resolve(s.Self.GUID, s.Self.CharacterName)
	seen := map[uint64]*liveObservedUnit{}
	for i := range s.NearbyPlayers {
		p := &s.NearbyPlayers[i]
		if old := seen[p.GUID]; old != nil {
			old.CharacterName, p.CharacterName = "", ""
			continue
		}
		seen[p.GUID] = p
		p.CharacterName = resolve(p.GUID, p.CharacterName)
	}

	// The caller has already filtered the view to positioned players on
	// this map. Count the leader and the visible intersection once per read.
	// Missing peers have no inferred status. Names are optional.
	if countable && len(seen) == len(s.NearbyPlayers) {
		s.Self.VisiblePartyCount = 1
		for _, m := range group.Members {
			if !m.Self && m.Online && seen[m.GUID] != nil {
				s.Self.VisiblePartyCount++
			}
		}
	}
}
