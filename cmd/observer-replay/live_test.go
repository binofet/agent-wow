package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestLiveBuddyUsesCurrentMovementAndStopsOnSessionChange(t *testing.T) {
	var stage atomic.Int32
	rpc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Method string }
		if r.Method != http.MethodPost || r.URL.Path != "/rpc" || json.NewDecoder(r.Body).Decode(&req) != nil {
			t.Error("invalid buddy RPC request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var result json.RawMessage
		switch req.Method {
		case "session.describe":
			result = json.RawMessage(`{"sessionId":"current","characterGuid":"1"}`)
			if stage.Load() == 3 {
				result = json.RawMessage(`{"sessionId":"replacement","characterGuid":"1"}`)
			}
		case "buddy-world.snapshot":
			anchor := `"discoveryAnchor":{"selfGuid":"1","mapId":349,"serverPositionRevision":"5",
				"x":1020,"y":-458,"z":-43,"orientation":1.3,"estimated":true,"ageMs":"100"},`
			if stage.Load() == 1 {
				anchor = strings.ReplaceAll(anchor, `"100"`, `"5000"`)
			}
			if stage.Load() == 2 {
				anchor = ""
			}
			result = json.RawMessage(`{
				"self":{"guid":"1","present":true,"mapKnown":true,"mapId":349,"positionKnown":true,
					"positionRevision":"5","x":1019,"y":-458,"z":-43,"orientation":0.3,
					"raceId":1,"classId":5,"level":40,"health":739,"maxHealth":900,
					"appearance":{"genderKnown":true,"gender":1,"displayId":50,"nativeDisplayId":50}},
				` + anchor + `
				"selfEquipment":[{"slot":4,"slotKnown":true,"metadataKnown":true,"itemGuid":"500","entry":2034},
					{"slot":5,"slotKnown":true,"itemGuid":"501"},{"slot":6,"slotKnown":true}]
			}`)
		default:
			t.Errorf("unexpected RPC method %q", req.Method)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(append(append([]byte(`{"jsonrpc":"2.0","id":1,"result":`), result...), '}'))
	}))
	defer rpc.Close()
	_, portText, err := net.SplitHostPort(rpc.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	buddy, err := openLiveBuddy(t.Context(), port, ViewCharacter{Name: "Arlen", GUID: 1}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	frame := buddy.initial
	if frame.pose.MapID != 349 || frame.pose.X != 1020 || frame.pose.Orientation != 1.3 || frame.actor.Class != 5 ||
		frame.actor.Health != 739 || frame.actor.Gender != 1 || frame.actor.DisplayID != 50 ||
		frame.actor.VisibleItems[4] != 2034 || !frame.actor.VisibleItemsKnown[4] ||
		frame.actor.VisibleItemsKnown[5] || !frame.actor.VisibleItemsKnown[6] {
		t.Fatalf("incorrect initial observation: %+v", frame)
	}
	stage.Store(1)
	frame, err = buddy.sample(t.Context())
	if err != nil || frame.pose.X != 1020 || frame.pose.Orientation != 1.3 {
		t.Fatalf("aged but retained movement was discarded: %+v, %v", frame.pose, err)
	}
	stage.Store(2)
	frame, err = buddy.sample(t.Context())
	if err != nil || frame.pose.X != 1019 {
		t.Fatalf("cleared movement displaced server pose: %+v, %v", frame.pose, err)
	}
	stage.Store(3)
	if _, err := buddy.sample(t.Context()); !errors.Is(err, errBuddySessionChanged) {
		t.Fatalf("viewer accepted session replacement: %v", err)
	}
}

func TestLiveAvatarKeepsStableAppearanceBeforeOwnCreate(t *testing.T) {
	previous := ViewCharacter{GenderKnown: true, Gender: 1, CustomizationKnown: true,
		Skin: 4, HairStyle: 7, NativeDisplayID: 49, DisplayID: 177, MountDisplayKnown: true, MountDisplayID: 246}
	current := keepAvatarAppearance(ViewCharacter{Gender: 0}, previous)
	if !current.GenderKnown || current.Gender != 1 || !current.CustomizationKnown || current.Skin != 4 ||
		current.HairStyle != 7 || current.NativeDisplayID != 49 || current.DisplayID != 0 ||
		current.MountDisplayKnown || current.MountDisplayID != 0 {
		t.Fatalf("transfer appearance = %+v", current)
	}
	fresh := keepAvatarAppearance(ViewCharacter{GenderKnown: true, CustomizationKnown: true, NativeDisplayID: 50}, current)
	if fresh.Gender != 0 || fresh.Skin != 0 || fresh.NativeDisplayID != 50 {
		t.Fatalf("fresh appearance overwritten: %+v", fresh)
	}
}
