package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// Both endpoints are disposable loopback fixtures. Only the viewer's normal
// HTTP reader talks to the input. The synthetic source accepts two fixed reads.
type observationFixture struct {
	source, input   *httptest.Server
	viewer          *liveBuddy
	calls, frames   atomic.Int32
	fault           atomic.Value
	arrived, resume chan struct{}
}

func fixturePort(s *httptest.Server) int { return s.Listener.Addr().(*net.TCPAddr).Port }

func newObservationFixture(t *testing.T, session string, guid uint64, mapID uint32) *observationFixture {
	t.Helper()
	f := &observationFixture{arrived: make(chan struct{}), resume: make(chan struct{})}
	f.fault.Store("")
	f.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		var req struct {
			Method, JSONRPC string
			ID              int
			Params          json.RawMessage
		}
		if r.Method != "POST" || r.RequestURI != "/rpc" || json.NewDecoder(r.Body).Decode(&req) != nil ||
			req.JSONRPC != "2.0" || req.ID != 1 || string(req.Params) != "{}" || r.Header.Get("X-Probe") != "" {
			t.Error("unexpected upstream request")
			w.WriteHeader(400)
			return
		}
		fault := f.fault.Load().(string)
		var result string
		switch req.Method {
		case "session.describe":
			id, body := session, guid
			if fault == "session" {
				id = "changed"
			}
			if fault == "body" {
				body++
			}
			result = fmt.Sprintf(`{"sessionId":%q,"characterGuid":"%d","hostMethods":["PRIVATE"],"account":"PRIVATE"}`, id, body)
			if fault == "roster" || fault == "foreign" || strings.HasPrefix(fault, "party-") {
				result = strings.Replace(result, `"hostMethods"`, `"methods":[{"name":"buddy-party.state"}],"hostMethods"`, 1)
			}
		case "buddy-party.state":
			id := session
			if fault == "foreign" {
				id = "other"
			}
			leader := guid
			if fault == "party-following" {
				leader = 3
			}
			result = fmt.Sprintf(`{"sessionId":%q,"group":{"known":true,"inGroup":true,"leaderGuid":"%d","members":[
 {"guid":"%d","self":true,"online":true,"name":"Ayla"},
 {"guid":"3","online":true,"name":"Orin"},
 {"guid":"4","name":"Offline"},
 {"guid":"5","online":true,"name":"Hidden"}]}}`, id, leader, guid)
			switch fault {
			case "party-duplicate":
				result = strings.Replace(result, `"guid":"5"`, `"guid":"3"`, 1)
			case "party-no-names":
				result = strings.ReplaceAll(result, `"name"`, `"missing"`)
			case "party-bystander":
				result = strings.Replace(result, `"guid":"3"`, `"guid":"7"`, 1)
			}
		case "buddy-world.snapshot":
			x := f.frames.Add(1)
			mapID := mapID
			body := guid
			switch fault {
			case "transfer":
				mapID = 429
			case "loaded", "stationary":
				mapID, x = 429, 42
				if fault == "loaded" {
					f.fault.Store("stationary")
				} else {
					f.fault.Store("pose")
				}
			case "mid-read":
				f.fault.Store("session")
				close(f.arrived)
				select {
				case <-f.resume:
				case <-r.Context().Done():
					return
				}
			case "self":
				body++
			case "error":
				fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"error":{"code":-1,"message":"PRIVATE"}}`)
				return
			case "redirect":
				http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
				return
			}
			result = fmt.Sprintf(`{
    "self":{"guid":"%d","present":true,"mapKnown":true,"mapId":%d,"positionKnown":true,
     "x":%d,"y":2,"z":3,"orientation":0.5,"raceId":1,"classId":5,"level":40,"health":71,"maxHealth":100,
     "name":"PRIVATE","appearance":{"genderKnown":true,"displayId":49,"other":"PRIVATE",
       "visibleItems":[{"slot":4,"entryId":123,"itemGuid":"PRIVATE"}]}},
    "owner":{"guid":"3","dynamicFlags":32,"present":true,"mapKnown":true,"mapId":%d,"positionKnown":true,"x":4,
     "raceId":1,"classId":1,"name":"PRIVATE","appearance":{"genderKnown":true}},
    "nearbyPlayers":[{"guid":"4","dynamicFlags":32,"name":"PRIVATE","present":true,"mapKnown":true,"mapId":%d,
      "positionKnown":true,"raceId":1,"classId":1,"appearance":{"genderKnown":true}},
      {"guid":"5","present":true,"mapKnown":true,"mapId":999,"positionKnown":true,
       "raceId":1,"classId":5,"appearance":{"genderKnown":true}}],
    "nearbyCreatures":[{"guid":"17379390962022744065","entry":123,"displayId":321,"present":true,
     "dynamicFlagsKnown":true,"dynamicFlags":32,
     "mapKnown":true,"mapId":%d,"positionKnown":true,"x":6,"name":"PRIVATE","trajectory":"PRIVATE"}],
    "selfEquipment":[{"slotKnown":true,"slot":5,"entry":99,"itemGuid":"PRIVATE"}],
    "events":["PRIVATE"],"chat":"PRIVATE","packets":"PRIVATE","partyMembers":["PRIVATE"],
    "inventoryBags":["PRIVATE"],"commands":["PRIVATE"]
   }`, body, mapID, x, mapID, mapID, mapID)
			switch fault {
			case "spoofed-count":
				result = strings.Replace(result, `"self":{`, `"self":{"visiblePartyCount":39,`, 1)
			case "party-separated":
				result = strings.Replace(result, `"dynamicFlags":32,"present":true`, `"dynamicFlags":32,"present":false`, 1)
			case "names", "renamed":
				result = strings.Replace(result, `"self":{`, `"self":{"characterName":"Ayla",`, 1)
				result = strings.Replace(result, `"guid":"4"`, `"guid":"4","characterName":"Éva"`, 1)
				result = strings.Replace(result, `"guid":"3"`, `"guid":"3","characterName":"Bad input"`, 1)
				result = strings.Replace(result, `"guid":"5"`, `"guid":"5","characterName":"Hidden"`, 1)
				result = strings.Replace(result, `"entry":123`, `"entry":123,"characterName":"Creature"`, 1)
				if fault == "renamed" {
					result = strings.Replace(result, "Éva", "Nora", 1)
				}
			case "flags":
				result = strings.Replace(result, `"self":{`, `"self":{"unitFlagsKnown":true,"unitFlags":4294967295,"healthKnown":true,"dynamicFlags":123,"unitBytes1":11,"entry":123,`, 1)
			case "duplicate":
				result = strings.Replace(result, `"self":{`, `"self":{"guid":"21",`, 1)
			case "missing":
				result = `{}`
			case "pose":
				result = strings.Replace(result, `"positionKnown":true`, `"positionKnown":false`, 1)
			case "map":
				result = strings.Replace(result, `"mapKnown":true`, `"mapKnown":false`, 1)
			case "absent":
				result = strings.Replace(result, `"present":true`, `"present":false`, 1)
			case "anchor", "moved", "lost", "wrong-map", "wrong-body", "wrong-revision", "unmarked", "invalid-anchor", "no-revision", "missing-self-rev", "missing-anchor-rev", "missing-both":
				// Reproduce the two reported offsets from server X=1 at fixed Y and Z.
				ax, rev, base, estimated := 63.32, 2, 2, true
				switch fault {
				case "moved":
					ax = 55.87
				case "wrong-map":
					mapID++
				case "wrong-body":
					body++
				case "wrong-revision":
					rev++
				case "no-revision":
					rev, base = 0, 0
				case "unmarked":
					estimated = false
				case "invalid-anchor":
					ax = 40001
				}
				result = strings.Replace(result, fmt.Sprintf(`"x":%d`, x), fmt.Sprintf(`"positionRevision":"%d","x":1`, base), 1)
				if fault != "lost" {
					result = fmt.Sprintf(`{"discoveryAnchor":{"selfGuid":"%d","mapId":%d,"serverPositionRevision":"%d","estimated":%t,"x":%g,"y":2,"z":3,"orientation":1,"sequence":"77","ageMs":"88","extra":"PRIVATE"},`, body, mapID, rev, estimated, ax) + result[1:]
					if fault == "missing-self-rev" || fault == "missing-both" {
						result = strings.Replace(result, `"positionRevision":"2",`, "", 1)
					}
					if fault == "missing-anchor-rev" || fault == "missing-both" {
						result = strings.Replace(result, `"serverPositionRevision":"2",`, "", 1)
					}
				}
			case "invalid":
				result = strings.Replace(result, `"y":2`, `"y":"PRIVATE"`, 1)
			}
		default:
			t.Error("optional or unrecognized method reached source")
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":1,"result":%s}`, result)
	}))
	t.Cleanup(f.source.Close)
	adapter, err := newObservationInput(fixturePort(f.source), session, guid)
	if err != nil {
		t.Fatal(err)
	}
	f.input = httptest.NewServer(adapter)
	t.Cleanup(f.input.Close)
	f.viewer, err = openLiveBuddy(t.Context(), fixturePort(f.input), ViewCharacter{Name: "Camera", GUID: guid}, session, true)
	if err != nil {
		t.Fatal(err)
	}
	b := f.viewer
	if !b.observationOnly || b.session != session || b.initial.actor.GUID != guid || b.initial.pose.MapID != mapID ||
		b.initial.pose.X != 1 || b.initial.actor.Health != 71 || b.initial.actor.VisibleItems[4] != 123 || b.initial.actor.VisibleItemsKnown[5] ||
		len(b.initial.scene) != 3 || !b.initial.scene[3].player || !b.initial.scene[4].player || b.initial.scene[17379390962022744065].character.DisplayID != 321 {
		t.Fatal("wrong scene, binding, or public appearance")
	}
	return f
}

func (f *observationFixture) assertEnded(t *testing.T) {
	t.Helper()
	f.fault.Store("") // restoring the former source must not revive this binding
	before := f.calls.Load()
	for _, method := range []string{"session.describe", "buddy-world.snapshot"} {
		var result json.RawMessage
		var rpc *liveRPCError
		if err := f.viewer.read(t.Context(), method, &result); !errors.As(err, &rpc) || rpc.code != -32000 || result != nil {
			t.Fatalf("%s did not stay closed: %v", method, err)
		}
	}
	if f.calls.Load() != before || !bytes.Equal(f.viewer.characterList(), []byte{0}) || f.viewer.initial.actor.GUID != 0 {
		t.Fatal("closed input retried or offered an old character")
	}
}

func TestObservationInputTwoLanes(t *testing.T) {
	world := newObservationFixture(t, "world", 11, 0)
	instance := newObservationFixture(t, "instance", 22, 429)
	world.fault.Store("mid-read")
	done := make(chan error, 1)
	go func() {
		_, err := world.viewer.sample(t.Context())
		done <- err
	}()
	select {
	case <-world.arrived:
	case err := <-done:
		t.Fatalf("World read ended before snapshot: %v", err)
	}
	// Keep the World request in flight while Instance advances. No shared
	// reader, cached result, cross-lane lock or dependence on clock delays.
	next, err := instance.viewer.sample(t.Context())
	close(world.resume)
	if err != nil || next.actor.GUID != 22 || next.pose.MapID != 429 || next.pose.X != 2 {
		t.Fatal("Instance failed during World read", err)
	}
	if err := <-done; err == nil {
		t.Fatal("World returned a frame across a session change")
	}
	world.assertEnded(t)
	next, err = instance.viewer.sample(t.Context())
	if err != nil || next.pose.X != 3 || next.actor.GUID != 22 {
		t.Fatal("World loss affected Instance", err)
	}
	instance.source.Close()
	if _, err := instance.viewer.sample(t.Context()); err == nil {
		t.Fatal("served frame after Instance disconnected")
	}
	instance.assertEnded(t)
}

func TestObservationInputLeaderMovement(t *testing.T) {
	for _, m := range []uint32{0, 429} {
		f := newObservationFixture(t, "leader", 11, m)
		for _, fault := range []string{"anchor", "moved", "lost", "anchor", "wrong-map", "wrong-body", "wrong-revision", "unmarked", "invalid-anchor", "no-revision", "missing-self-rev", "missing-anchor-rev", "missing-both"} {
			f.fault.Store(fault)
			var raw json.RawMessage
			if err := f.viewer.read(t.Context(), "buddy-world.snapshot", &raw); err != nil {
				t.Fatal(err)
			}
			var scene struct {
				Self struct {
					X                float32
					PositionRevision string
				}
				DiscoveryAnchor map[string]any
			}
			if err := json.Unmarshal(raw, &scene); err != nil {
				t.Fatal(err)
			}
			want := f.viewer.initial.pose
			a := scene.DiscoveryAnchor
			if fault == "anchor" || fault == "moved" {
				want = ViewPose{MapID: m, X: 63.32, Y: 2, Z: 3, Orientation: 1}
				if fault == "moved" {
					want.X = 55.87
				}
				if scene.Self.PositionRevision != "2" || a["estimated"] != true || a["serverPositionRevision"] != "2" || a["selfGuid"] != "11" {
					t.Fatal("lost estimate binding")
				}
				for k := range a {
					switch k {
					case "mapId", "x", "y", "z", "orientation", "estimated", "selfGuid", "serverPositionRevision":
					default:
						t.Errorf("unexpected anchor field %s", k)
					}
				}
			} else if a != nil || scene.Self.PositionRevision != "" {
				t.Errorf("%s retained movement evidence", fault)
			}
			frame, err := f.viewer.sample(t.Context())
			if err != nil || frame.pose != want || scene.Self.X != 1 {
				t.Fatalf("map %d %s: self %v pose %+v want %+v err %v", m, fault, scene.Self.X, frame.pose, want, err)
			}
		}
	}
}

func TestObservationInputLoss(t *testing.T) {
	for _, fault := range []string{"session", "body", "self", "missing", "pose", "map", "absent", "invalid", "duplicate", "error", "redirect", "disconnect"} {
		t.Run(fault, func(t *testing.T) {
			world := newObservationFixture(t, "world", 11, 0)
			f := newObservationFixture(t, "instance", 22, 429)
			if fault == "disconnect" {
				f.source.Close()
			}
			f.fault.Store(fault)
			frame, err := f.viewer.sample(t.Context())
			if err == nil || frame.actor.GUID != 0 || frame.scene != nil {
				t.Fatal("failed observation returned a scene")
			}
			f.assertEnded(t)
			if next, err := world.viewer.sample(t.Context()); err != nil || next.actor.GUID != 11 || next.pose.X != 2 {
				t.Fatal("Instance loss affected World", err)
			}
		})
	}
}

func TestObservationInputViewer(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	b := f.viewer
	if list := b.characterList(); len(list) == 0 || list[0] != 1 {
		t.Fatal("no character selection")
	}
	// Run the normal viewer, wholly in memory.
	// Drop the input after scene entry and check that the next read ends it.
	server, client := net.Pipe()
	defer client.Close()
	wire := &worldWire{Conn: server}
	done := make(chan error, 1)
	go func() {
		done <- b.send(t.Context(), wire)
		server.Close()
	}()
	if _, err := client.Read(make([]byte, 1)); err != nil {
		t.Fatal("viewer never entered the scene", err)
	}
	f.input.Close()
	if n, err := io.Copy(io.Discard, client); err != nil || n == 0 {
		t.Fatal("no scene", err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "live buddy feed stopped") || !b.ended {
		t.Fatal("viewer did not stop on transport loss", err)
	}
	if len(wire.liveNames) != 0 || b.initial.actor.GUID != 0 {
		t.Fatal("unexpected names or stale scene")
	}
}

func TestObservationInputAllowlist(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	request := func(method string) string {
		return fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"params":{},"method":%q}`, method)
	}
	post := func(body string, status int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/rpc", strings.NewReader(body))
		req.Host = f.input.Listener.Addr().String()
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Probe", "PRIVATE")
		w := httptest.NewRecorder()
		f.input.Config.Handler.ServeHTTP(w, req)
		if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "PRIVATE") {
			t.Fatalf("unexpected status, caching or private data (status %d)", w.Code)
		}
		return w.Body.String()
	}
	before := f.calls.Load()
	for _, method := range []string{"session.visual_events", "buddy-party.state", "buddy-chat.poll", "buddy-inventory.loot_events", "session.send_event", "session.logout", "buddy-actions.cast", "PRIVATE"} {
		if !strings.Contains(post(request(method), 200), `"code":-32601`) {
			t.Fatal("accepted unsupported method")
		}
	}
	good := request("buddy-world.snapshot")
	for _, body := range []string{
		strings.Replace(good, "{}", `{"includePartyMembers":true}`, 1),
		strings.Replace(good, "{}", `{"source":"PRIVATE"}`, 1),
		strings.Replace(good, "{}", "null", 1),
		strings.Replace(good, `"id":1`, `"id":"PRIVATE"`, 1),
		strings.Replace(good, `"id":1`, `"id":1,"method":"session.logout"`, 1),
		strings.Replace(good, `"id":1`, `"id":1,"route":"PRIVATE"`, 1),
		"[" + good + "]", good + good,
	} {
		post(body, 400)
	}
	if f.calls.Load() != before {
		t.Fatal("refused request reached source")
	}
	if got := post(request("session.describe"), 200); got != `{"jsonrpc":"2.0","id":1,"result":{"sessionId":"scene","characterGuid":"11","observationOnly":true}}` {
		t.Fatal("description was not confined to the binding")
	}
	raw := post(good, 200)
	for _, field := range []string{"owner", "partyMembers", "selfEquipment", "itemGuid", "name", "inventoryBags", "chat", "events", "packets", "commands", "trajectory"} {
		if strings.Contains(raw, `"`+field+`"`) {
			t.Fatalf("unexpected field %s", field)
		}
	}
	if f.calls.Load() != before+4 || !strings.Contains(raw, `"nearbyCreatures"`) || !strings.Contains(raw, `"entryId":123`) {
		t.Fatal("missing bracketed reads or visible scene")
	}
	f.fault.Store("error")
	if got := post(good, 200); strings.Contains(got, `"result"`) || !strings.Contains(got, `"code":-32000`) {
		t.Fatal("failed read returned a result")
	}
}

func TestObservationInputRequiresBinding(t *testing.T) {
	for _, tc := range []struct {
		port    int
		session string
		guid    uint64
	}{
		{0, "scene", 11}, {65536, "scene", 11}, {1, "", 11}, {1, "auto", 11}, {1, "scene", 0}, {1, "scene", 1 << 48},
	} {
		if _, err := newObservationInput(tc.port, tc.session, tc.guid); err == nil {
			t.Fatal("accepted invalid binding")
		}
	}
	f := newObservationFixture(t, "scene", 11, 0)
	for _, wrong := range []struct {
		session string
		guid    uint64
	}{{"other", 11}, {"scene", 12}} {
		adapter, err := newObservationInput(fixturePort(f.source), wrong.session, wrong.guid)
		if err != nil {
			t.Fatal(err)
		}
		input := httptest.NewServer(adapter)
		_, err = openLiveBuddy(t.Context(), fixturePort(input), ViewCharacter{Name: "Camera", GUID: wrong.guid}, wrong.session, true)
		input.Close()
		if err == nil || f.frames.Load() != 1 {
			t.Fatal("observed a different initial session or body")
		}
	}
}

func TestObservationViewerChecksBindingBeforeSnapshot(t *testing.T) {
	f := newObservationFixture(t, "world", 11, 0)
	for _, tc := range []struct {
		endpoint *httptest.Server
		session  string
		guid     uint64
	}{
		{f.source, "world", 11}, // ordinary RPC, same session and body
		{f.input, "west", 11},
		{f.input, "", 11},
		{f.input, "world", 22},
	} {
		profile := ViewCharacter{Name: "Camera", GUID: tc.guid}
		b, err := openLiveBuddy(t.Context(), fixturePort(tc.endpoint), profile, tc.session, true)
		if err == nil || b != nil || f.frames.Load() != 1 {
			t.Fatal("viewer sampled or accepted an unfiltered or mismatched endpoint")
		}
	}
}

func TestObservationViewerNeverRequestsOptionalData(t *testing.T) {
	f := newObservationFixture(t, "world", 11, 0)
	// Count requests at the viewer boundary, before the input's own filter.
	var calls atomic.Int32
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var req struct{ Method string }
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != "session.describe" {
			t.Error("request other than identity check reached replacement")
		}
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"sessionId":"world","characterGuid":"11"}}`)
	}))
	defer replacement.Close()
	b := f.viewer
	b.url = replacement.URL + "/rpc"
	party := b.readPartyNames(t.Context())
	events := b.openVisualEvents(t.Context())
	if party.SessionID != "" || events.enabled || calls.Load() != 0 {
		t.Fatal("optional request left viewer")
	}
	if _, err := b.sample(t.Context()); !errors.Is(err, errBuddySessionChanged) || calls.Load() != 1 {
		t.Fatal("viewer accepted loss of the filtered marker")
	}
	b.url = f.input.URL + "/rpc"
	if !b.ended || b.initial.actor.GUID != 0 || !bytes.Equal(b.characterList(), []byte{0}) || f.frames.Load() != 1 {
		t.Fatal("lost viewer revived or retained a stale scene")
	}
}

func TestObservationInputLocalHTTPOnly(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	before := f.calls.Load()
	for _, alter := range []func(*http.Request){
		func(r *http.Request) { r.Method = "GET" },
		func(r *http.Request) { r.RequestURI = "/rpc?target=other" },
		func(r *http.Request) { r.Host = "other.invalid" },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
	} {
		req := httptest.NewRequest("POST", "/rpc", strings.NewReader(`{"jsonrpc":"2.0","id":1,"params":{},"method":"session.describe"}`))
		req.Host = f.input.Listener.Addr().String()
		req.Header.Set("Content-Type", "application/json")
		alter(req)
		w := httptest.NewRecorder()
		f.input.Config.Handler.ServeHTTP(w, req)
		if w.Code < 400 || f.calls.Load() != before {
			t.Fatal("unexpected HTTP request admitted")
		}
	}
}

func TestObservationInputSelfFields(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	f.fault.Store("flags")
	var snapshot struct {
		Self                           map[string]json.RawMessage
		NearbyPlayers, NearbyCreatures []map[string]json.RawMessage
	}
	if err := f.viewer.read(t.Context(), "buddy-world.snapshot", &snapshot); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"healthKnown", "dynamicFlags", "unitBytes1", "entry"} {
		if _, ok := snapshot.Self[key]; ok {
			t.Errorf("unexpected self field %s", key)
		}
	}
	if len(snapshot.NearbyPlayers) != 2 || len(snapshot.NearbyCreatures) != 1 {
		t.Fatal("expected owner, nearby player and creature")
	}
	for _, player := range snapshot.NearbyPlayers {
		if player["dynamicFlags"] != nil || player["dynamicFlagsKnown"] != nil {
			t.Errorf("unused dynamic flags on player %s", player["guid"])
		}
	}
	creature := snapshot.NearbyCreatures[0]
	if string(creature["dynamicFlagsKnown"]) != "true" || string(creature["dynamicFlags"]) != "32" {
		t.Error("lost known creature flags")
	}
	var flags uint32
	if json.Unmarshal(snapshot.Self["unitFlags"], &flags) != nil || flags != viewerVisualUnitFlags || string(snapshot.Self["unitFlagsKnown"]) != "true" {
		t.Error("self flags not limited to observed animation bits")
	}
}

func TestObservationRendererDisconnectRetiresSelection(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	server, client := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() {
		playback := &playbackServer{recording: f.viewer}
		done <- playback.playWorld(t.Context(), &worldWire{Conn: server})
		server.Close()
	}()
	viewer := worldconn.New(client)
	for moves := 0; moves < 2; {
		op, _, err := viewer.ReadPacket()
		if err != nil {
			t.Fatal("viewer never advanced", err)
		}
		if op == opcode.SMSGMonsterMove {
			moves++
		}
	}
	client.Close()
	<-done
	before := f.calls.Load()
	if !f.viewer.ended || !bytes.Equal(f.viewer.characterList(), []byte{0}) ||
		f.viewer.initial.actor.GUID != 0 || f.calls.Load() != before {
		t.Fatal("viewer reused an observation after renderer disconnect")
	}
}

func TestObservationInputMapLoad(t *testing.T) {
	for _, fault := range []string{"input", "source", "body", "session", "pose", "different-map", "loaded", "no-ack"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f := newObservationFixture(t, "scene", 11, 0)
			server, client := net.Pipe()
			defer client.Close()
			world := &worldWire{Conn: server, teleportAck: make(chan struct{}, 1)}
			playback := &playbackServer{recording: f.viewer}
			done := make(chan error, 1)
			go func() { done <- playback.playWorld(t.Context(), world); server.Close() }()
			viewer := worldconn.New(client)
			for {
				op, _, err := viewer.ReadPacket()
				if err != nil {
					t.Fatal("viewer failed before transfer", err)
				}
				if op == opcode.SMSGLoginVerifyWorld {
					f.fault.Store("transfer")
				}
				if op == opcode.SMSGNewWorld {
					break
				}
			}
			// Interrupt the input during the load, before the new map is ready.
			switch fault {
			case "input":
				f.input.Close()
			case "source":
				f.source.Close()
			case "no-ack":
				f.fault.Store("session")
			default:
				f.fault.Store(fault)
			}
			if fault != "no-ack" {
				if _, err := viewer.WritePacket(opcode.MSGMoveWorldportAck, nil); err != nil {
					t.Fatal(err)
				}
			}
			var updates, moves int
			for {
				op, body, err := viewer.ReadPacket()
				if err != nil {
					break
				}
				if op == opcode.SMSGNewWorld {
					t.Fatal("unexpected second transfer")
				}
				if op == opcode.SMSGUpdateObject {
					updates++
					if updates == 1 && fault == "loaded" {
						pose := liveWorldPosition(ViewPose{MapID: 429, X: 42, Y: 2, Z: 3, Orientation: 0.5})
						if !bytes.Contains(body, pose[4:]) {
							t.Error("created avatar at pre-load pose")
						}
					}
				}
				if op == opcode.SMSGMonsterMove || op == opcode.MSGMoveTeleportAck {
					moves++
				}
			}
			err := <-done
			if err == nil || !f.viewer.ended || f.viewer.initial.actor.GUID != 0 {
				t.Fatal("selection survived lost input", err)
			}
			if fault == "no-ack" && !errors.Is(err, errBuddySessionChanged) {
				t.Fatal("failed to observe identity loss during map load", err)
			}
			if fault == "loaded" {
				// The fresh scene and the following stationary sample agree. Only the
				// initial facing spline is needed before the final missing pose.
				if updates != 4 || moves != 1 {
					t.Fatalf("post-load updates=%d moves=%d", updates, moves)
				}
			} else if updates != 0 || moves != 0 {
				t.Fatalf("stale scene after load: updates=%d moves=%d", updates, moves)
			}
		})
	}
}

func TestObservationInputVisiblePartyCount(t *testing.T) {
	for _, mapID := range []uint32{0, 429} {
		f := newObservationFixture(t, "leader", 11, mapID)
		for _, tc := range []struct {
			mode string
			want int
		}{
			{"roster", 2}, // leader + owner, one offline, one off-map
			{"party-separated", 1},
			{"party-bystander", 1},
			{"party-no-names", 2},
			{"party-following", 0},
			{"foreign", 0},
			{"party-duplicate", 0},
			{"spoofed-count", 0},
			{"roster", 2},
		} {
			f.fault.Store(tc.mode)
			var raw json.RawMessage
			if err := f.viewer.read(t.Context(), "buddy-world.snapshot", &raw); err != nil {
				t.Fatal(err)
			}
			var scene observationScene
			if err := json.Unmarshal(raw, &scene); err != nil {
				t.Fatal(err)
			}
			if scene.Self.VisiblePartyCount != tc.want || bytes.Contains(raw, []byte(`"visiblePartyCount"`)) != (tc.want != 0) {
				t.Fatalf("map %d, %s: got %d, want %d (zero means absent)", mapID, tc.mode, scene.Self.VisiblePartyCount, tc.want)
			}
			for _, private := range []string{"leaderGuid", "members", "Hidden", "Offline", "PRIVATE"} {
				if bytes.Contains(raw, []byte(private)) {
					t.Fatalf("%s: private field in filtered scene", tc.mode)
				}
			}
		}
	}
}

func TestObservationInputPublicNames(t *testing.T) {
	f := newObservationFixture(t, "scene", 11, 0)
	sample := func(mode string) liveFrame {
		t.Helper()
		f.fault.Store(mode)
		frame, err := f.viewer.sample(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return frame
	}
	blank := f.viewer.initial
	if len(blank.publicNames) != 0 || len(sample("foreign").publicNames) != 0 {
		t.Fatal("camera alias or foreign roster")
	}
	group := sample("roster")
	if len(group.publicNames) != 2 || group.actor.Name != "Ayla" || group.publicNames[3].Name != "Orin" {
		t.Fatal("wrong visible roster")
	}
	f.fault.Store("names")
	var raw json.RawMessage
	if err := f.viewer.read(t.Context(), "buddy-world.snapshot", &raw); err != nil || bytes.Count(raw, []byte(`"characterName"`)) != 2 || bytes.Contains(raw, []byte("PRIVATE")) {
		t.Fatal("public projection")
	}
	first := sample("names")
	if len(first.publicNames) != 2 || first.publicNames[4].Name != "Éva" || first.publicNames[11].Name != "Ayla" {
		t.Fatal("missing observed names")
	}
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	w := &worldWire{Conn: server}
	reader := worldconn.New(client)
	if err := w.replacePublicNames(liveFrame{}, group); err != nil {
		t.Fatal(err)
	}
	check := func(previous, next liveFrame, name string) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- w.replacePublicNames(previous, next) }()
		op, body, err := reader.ReadPacket()
		if err != nil || op != opcode.SMSGNameQueryResponse || !bytes.Equal(body, viewerNameResponse(ViewCharacter{GUID: 4, Name: name, Race: 1, Class: 1})) {
			t.Fatal("late name reply", err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if _, ok := w.liveNames[3]; ok {
			t.Fatal("stale roster")
		}
	}
	check(group, first, "Éva")
	second := sample("renamed")
	check(first, second, "Nora")
	if err := w.replacePublicNames(second, sample("transfer")); err != nil || len(w.liveNames) != 0 {
		t.Fatal("old map names")
	}
}

func TestObservationSelfAuraBeforePeers(t *testing.T) {
	const self = 0x120034
	for _, filtered := range []bool{true, false} {
		t.Run(fmt.Sprintf("filtered=%t", filtered), func(t *testing.T) {
			f := newObservationFixture(t, "scene", self, 0)
			b := f.viewer
			b.observationOnly = filtered
			server, client := net.Pipe()
			defer client.Close()
			w := &worldWire{Conn: server, teleportAck: make(chan struct{}, 1)}
			done := make(chan error, 1)
			go func() {
				defer server.Close()
				seq := new(liveSequence)
				err := b.enter(w, opcode.SMSGLoginVerifyWorld, b.initial, seq)
				if err == nil && filtered {
					f.fault.Store("loaded")
					next := liveFrame{pose: ViewPose{MapID: 429}}
					err = b.transfer(t.Context(), w, &next, seq, nil)
				}
				done <- err
			}()
			viewer := worldconn.New(client)
			read := func(want uint16) []byte {
				t.Helper()
				op, body, err := viewer.ReadPacket()
				if err != nil || op != want {
					t.Fatalf("got opcode %#x, want %#x: %v", op, want, err)
				}
				return body
			}
			scene := func() {
				t.Helper()
				if !bytes.HasPrefix(read(opcode.SMSGUpdateObject), []byte{1, 0, 0, 0, 3, 5, 0x34, 0x12, 4, 0x31, 0}) {
					t.Fatal("missing self create")
				}
				if filtered && !bytes.Equal(read(opcode.SMSGAuraUpdateAll), []byte{5, 0x34, 0x12}) {
					t.Fatal("expected only packed self GUID")
				}
				read(opcode.SMSGClientControlUpdate)
				read(opcode.SMSGTimeSyncReq)
				read(opcode.SMSGMonsterMove)
				for range 3 {
					read(opcode.SMSGUpdateObject)
				}
			}
			read(opcode.SMSGLoginVerifyWorld)
			scene()
			if filtered {
				read(opcode.SMSGTransferPending)
				read(opcode.SMSGNewWorld)
				w.teleportAck <- struct{}{}
				scene()
			}
			if op, _, err := viewer.ReadPacket(); err == nil {
				t.Fatalf("unexpected trailing opcode %#x", op)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}
