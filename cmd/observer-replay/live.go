package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/agent-wow/agent-wow/pkg/maps"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const snapshotInterval = 250 * time.Millisecond
const maxSnapshotBytes = 1 << 20

var errMissingPose = errors.New("buddy has no current map position")
var errBuddySessionChanged = errors.New("buddy session changed")

type liveBuddy struct {
	url             string
	client          *http.Client
	character       ViewCharacter
	session         string
	observationOnly bool
	packets         bool // The input also carries the server's own packets.
	ended           bool
	initial         liveFrame
	presentation    viewPresentation
	partyChat       bool
	eventFeed       bool
	wireCapturePath string
}

type liveFrame struct {
	states      map[uint32]int32
	publicNames map[uint64]ViewCharacter
	creatures   map[uint64]visibleCreature
	pose        ViewPose
	actor       ViewCharacter
	visuals     LiveActionVisuals
	scene       map[uint64]liveSceneUnit
	combat      liveCombatFeed
	ui          liveInterface
	pets        map[uint64]livePet
}

type liveSequence struct {
	started      time.Time
	moveOrder    uint32
	splineID     uint32
	groupCounter uint32
}

type buddySession struct {
	Methods         []struct{ Name string } `json:"methods,omitempty"`
	SessionID       string                  `json:"sessionId"`
	CharacterGUID   string                  `json:"characterGuid"`
	ObservationOnly bool                    `json:"observationOnly,omitempty"`
	Packets         bool                    `json:"packets,omitempty"`
}

// liveSelfState contains only what the viewer uses to draw its own avatar.
type liveSelfState struct {
	CharacterName string `json:"characterName,omitempty"`
	ViewPose
	GUID            uint64          `json:"guid,string"`
	Present         bool            `json:"present,omitempty"`
	MapKnown        bool            `json:"mapKnown,omitempty"`
	PositionKnown   bool            `json:"positionKnown,omitempty"`
	RaceID          uint32          `json:"raceId,omitempty"`
	ClassID         uint32          `json:"classId,omitempty"`
	Level           uint32          `json:"level,omitempty"`
	Health          uint32          `json:"health,omitempty"`
	MaxHealth       uint32          `json:"maxHealth,omitempty"`
	Power           uint32          `json:"power,omitempty"`
	MaxPower        uint32          `json:"maxPower,omitempty"`
	PowerType       uint32          `json:"powerType,omitempty"`
	PowerKnown      bool            `json:"powerKnown,omitempty"`
	FactionTemplate uint32          `json:"factionTemplate,omitempty"`
	WalkSpeed       float32         `json:"walkSpeed,omitempty"`
	RunSpeed        float32         `json:"runSpeed,omitempty"`
	Appearance      *liveAppearance `json:"appearance,omitempty"`
}

// Only the pose and its binding cross the observation boundary.
type liveDiscoveryAnchor struct {
	ViewPose
	SelfGUID               uint64 `json:"selfGuid,string"`
	ServerPositionRevision uint64 `json:"serverPositionRevision,string"`
	Estimated              bool   `json:"estimated"`
}

func (a *liveDiscoveryAnchor) matches(p liveSelfState, revision uint64) bool {
	return a != nil && a.Estimated && a.SelfGUID == p.GUID && a.MapID == p.MapID &&
		revision != 0 && a.ServerPositionRevision == revision && liveWorldPosition(a.ViewPose) != nil
}

type liveSnapshot struct {
	Owner           liveObservedUnit
	NearbyPlayers   []liveObservedUnit
	NearbyCreatures []liveObservedUnit
	Self            struct {
		liveSelfState
		LiveActionVisuals
		PositionRevision uint64           `json:"positionRevision,string"`
		WorldStates      map[uint32]int32 `json:"worldStates"`
		Combat           liveCombatFeed
		Auras            []liveAuraRow
		ActionButtons    []liveActionButton `json:"actionButtons"`
		KnownSpells      []uint32           `json:"knownSpells"`
		ShapeshiftForm   *uint8             `json:"shapeshiftForm"`
<<<<<<< HEAD
		Pets             []livePet          `json:"pets"`
=======
		UnitBytes1       *uint32            `json:"unitBytes1"`
>>>>>>> kalecgos/self-stand-state
		Group            *liveGroup
	}
	DiscoveryAnchor *liveDiscoveryAnchor
	SelfEquipment   []struct {
		Slot          uint32
		SlotKnown     bool
		MetadataKnown bool
		ItemGUID      string
		Entry         uint32
	}
}

func openLiveBuddy(ctx context.Context, port int, profile ViewCharacter, expectedSession string, requireObservation bool) (*liveBuddy, error) {
	buddy, err := bindLiveBuddy(ctx, port, profile)
	if err != nil {
		return nil, err
	}
	// The launcher's earlier check cannot establish what is listening now.
	// Reject mismatched inputs before reading even the selection snapshot.
	if requireObservation && !buddy.observationOnly {
		return nil, errors.New("expected a filtered observation input")
	}
	if (expectedSession != "" || buddy.observationOnly) && buddy.session != expectedSession {
		return nil, errors.New("live buddy session does not match --buddy-session")
	}
	buddy.initial, err = buddy.sample(ctx)
	if err != nil {
		return nil, err
	}
	buddy.character.Race, buddy.character.Class, buddy.character.Level = buddy.initial.actor.Race, buddy.initial.actor.Class, buddy.initial.actor.Level
	if liveSelfCreate(buddy.initial.actor, buddy.initial.pose, 0) == nil {
		return nil, errors.New("buddy has no current race or class for the viewer avatar")
	}
	return buddy, nil
}

func bindLiveBuddy(ctx context.Context, port int, profile ViewCharacter) (*liveBuddy, error) {
	if port <= 0 || port > 65535 || profile.GUID == 0 || profile.GUID>>48 != 0 || !validCharacterName(profile.Name) {
		return nil, errors.New("live buddy requires a valid local RPC port, character name and player GUID")
	}
	buddy := loopbackReader(port, profile)
	buddy.client.Timeout = 1500 * time.Millisecond
	session, err := buddy.describe(ctx)
	if err != nil {
		return nil, err
	}
	buddy.session = session.SessionID
	buddy.observationOnly = session.ObservationOnly
	buddy.packets = session.ObservationOnly && session.Packets
	return buddy, nil
}

func loopbackReader(port int, profile ViewCharacter) *liveBuddy {
	return &liveBuddy{
		url: "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/rpc",
		client: &http.Client{
			Transport: &http.Transport{MaxIdleConnsPerHost: 1, IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		character: profile,
	}
}

func (b *liveBuddy) describe(ctx context.Context) (buddySession, error) {
	var result buddySession
	err := b.read(ctx, "session.describe", &result)
	if err != nil {
		return result, err
	}
	guid := strconv.FormatUint(b.character.GUID, 10)
	if result.CharacterGUID != guid || result.SessionID == "" || b.observationOnly && !result.ObservationOnly {
		return result, errBuddySessionChanged
	}
	return result, nil
}

func (b *liveBuddy) sample(ctx context.Context) (liveFrame, error) {
	if b.ended {
		return liveFrame{}, errBuddySessionChanged
	}
	frame, err := b.readFrame(ctx)
	if err != nil && b.observationOnly {
		// This input is bound once. Never offer an earlier character selection
		// or resume sampling after losing the input, even on a transport error.
		b.endObservation()
	}
	return frame, err
}

func (b *liveBuddy) endObservation() {
	if b.ended {
		return
	}
	// Selection and initial scene entry can fail before the update loop.
	// Tell the recorder to withdraw even when the listener is still open.
	log.Print("live buddy feed stopped: observation input ended")
	b.ended = true
	b.initial = liveFrame{}
}

func (b *liveBuddy) readFrame(ctx context.Context) (liveFrame, error) {
	// A former input port can be reused by a regular RPC service. Check
	// before the read as well as after it, including after a map load.
	if b.observationOnly {
		session, err := b.describe(ctx)
		if err != nil {
			return liveFrame{}, err
		}
		if session.SessionID != b.session {
			return liveFrame{}, errBuddySessionChanged
		}
	}
	var snapshot liveSnapshot
	if err := b.read(ctx, "buddy-world.snapshot", &snapshot); err != nil {
		return liveFrame{}, err
	}
	session, err := b.describe(ctx)
	if err != nil {
		return liveFrame{}, err
	}
	if session.SessionID != b.session || snapshot.Self.GUID != b.character.GUID {
		return liveFrame{}, errBuddySessionChanged
	}
	p := snapshot.Self
	if !p.Present || !p.MapKnown || !p.PositionKnown || liveWorldPosition(p.ViewPose) == nil {
		return liveFrame{}, errMissingPose
	}
	pose := p.ViewPose
	a := snapshot.DiscoveryAnchor
	// The last client-written pose stays usable while the buddy explicitly
	// retains its anchor on this server revision. Aging alone supplies no new pose.
	if a.matches(p.liveSelfState, p.PositionRevision) {
		pose = a.ViewPose
	}
	c := b.character
	if p.RaceID != 0 && p.RaceID <= 255 {
		c.Race = uint8(p.RaceID)
	}
	if p.ClassID != 0 && p.ClassID <= 255 {
		c.Class = uint8(p.ClassID)
	}
	if p.Level != 0 && p.Level <= 255 {
		c.Level = uint8(p.Level)
	}
	if appearance := p.Appearance; appearance != nil {
		if appearance.GenderKnown && appearance.Gender <= 1 {
			c.Gender, c.GenderKnown = uint8(appearance.Gender), true
		}
		c.DisplayID, c.NativeDisplayID = appearance.DisplayID, appearance.NativeDisplayID
		c.MountDisplayID, c.MountDisplayKnown = appearance.MountDisplayID, appearance.MountDisplayKnown
		c.CustomizationKnown = appearance.CustomizationKnown
		c.Skin, c.Face, c.HairStyle, c.HairColor, c.FacialHair = appearance.Skin, appearance.Face, appearance.HairStyle, appearance.HairColor, appearance.FacialHair
	}
	c.Health, c.MaxHealth, c.Power, c.MaxPower, c.PowerType = p.Health, p.MaxHealth, p.Power, p.MaxPower, p.PowerType
	c.PowerKnown = p.PowerKnown
	c.Faction, c.WalkSpeed, c.RunSpeed = p.FactionTemplate, p.WalkSpeed, p.RunSpeed
	for _, slot := range snapshot.SelfEquipment {
		if slot.SlotKnown && slot.Slot < uint32(len(c.VisibleItems)) && (slot.MetadataKnown || slot.ItemGUID == "" || slot.ItemGUID == "0") {
			c.VisibleItems[slot.Slot] = slot.Entry
			c.VisibleItemsKnown[slot.Slot] = true
		}
	}
	c = withObservedVisibleItems(c, p.Appearance)
	frame := liveFrame{pose: pose, actor: c, visuals: p.LiveActionVisuals, scene: snapshot.scene(p.MapID, p.GUID)}
	if b.observationOnly {
		frame.combat = p.Combat
		frame.ui = snapshot.ownInterface(p.GUID)
		frame.states = p.WorldStates
		frame.pets = livePets(p.Pets)
		frame.publicNames = frame.observedNames(p.CharacterName, snapshot.NearbyPlayers)
		frame.ui.group.addNames(frame.publicNames)
		frame.creatures = frame.observedCreatures(snapshot.NearbyCreatures)
		if self, ok := frame.publicNames[p.GUID]; ok {
			frame.actor.Name = self.Name
		}
	}
	return frame, nil
}

func (b *liveBuddy) read(ctx context.Context, method string, result any) error {
	return b.readWithParams(ctx, method, struct{}{}, result)
}

type liveRPCError struct {
	method string
	code   int
}

func (e *liveRPCError) Error() string {
	return fmt.Sprintf("%s: RPC error %d", e.method, e.code)
}

func (b *liveBuddy) readWithParams(ctx context.Context, method string, params any, result any) error {
	if b.observationOnly && method != "session.describe" && method != "buddy-world.snapshot" &&
		!(b.packets && method == packetsMethod) {
		return errors.New("optional reads unavailable for observation input")
	}
	// The viewer never supplies RPC methods, arguments, or network addresses.
	body, err := json.Marshal(struct {
		Version string `json:"jsonrpc"`
		ID      int    `json:"id"`
		Params  any    `json:"params"`
		Method  string `json:"method"`
	}{"2.0", 1, params, method})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP status %d", method, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSnapshotBytes+1))
	if err != nil {
		return fmt.Errorf("%s: read response: %w", method, err)
	}
	if len(raw) > maxSnapshotBytes {
		return fmt.Errorf("%s: oversized reply", method)
	}
	var reply struct {
		Version string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	// Reject duplicate members throughout the reply. A second sessionId or
	// self.guid must not silently supersede a conflicting binding.
	if err := jsonv2.Unmarshal(raw, &reply); err != nil || reply.Version != "2.0" || reply.ID != 1 {
		return fmt.Errorf("%s: invalid RPC reply", method)
	}
	if reply.Error != nil {
		return &liveRPCError{method: method, code: reply.Error.Code}
	}
	if len(reply.Result) == 0 || json.Unmarshal(reply.Result, result) != nil {
		return fmt.Errorf("%s: invalid RPC result", method)
	}
	return nil
}

func (b *liveBuddy) characterGUID() uint64 { return b.character.GUID }

func (b *liveBuddy) characterList() []byte {
	if b.observationOnly {
		frame, err := b.sample(context.Background())
		if err != nil {
			return []byte{0}
		}
		b.initial = frame
	}
	return liveCharacterList(b.selectionCharacter(), b.initial.pose)
}

func (b *liveBuddy) selectionCharacter() ViewCharacter {
	c := b.initial.actor
	c.ZoneID = 12
	if b.initial.pose.MapID == 349 {
		c.ZoneID = 2100 // Maraudon
	}
	return b.presentation.character(c)
}

func (b *liveBuddy) send(ctx context.Context, world *worldWire) error {
	if b.observationOnly {
		// Losing the renderer also ends this take, even if the source is healthy.
		defer b.endObservation()
		defer world.replacePublicNames(liveFrame{}, liveFrame{})
		defer world.equipment.replace(liveFrame{})
	}
	if b.packets {
		return b.sendPackets(ctx, world)
	}
	visuals := b.openVisualEvents(ctx)
	party := b.readPartyNames(ctx)
	previous, err := b.sample(ctx)
	if err != nil {
		return err
	}
	previous.actor = keepAvatarAppearance(previous.actor, b.initial.actor)
	if b.observationOnly {
		if err := world.replacePublicNames(liveFrame{}, previous); err != nil {
			return err
		}
	} else {
		b.publishNames(world, previous, party, nil)
	}
	previous = b.presentation.frame(previous)
	previous.visuals = previous.visuals.whileLoading(world)
	sequence := liveSequence{started: time.Now()}
	if err := b.enter(world, opcode.SMSGLoginVerifyWorld, previous, &sequence); err != nil {
		return err
	}
	combat := newLiveCombatPlayback(previous.combat)
	defer combat.timer.Stop()
	log.Printf("Viewer attached live to %s in %s", b.character.Name, maps.MapName(previous.pose.MapID))
	if b.eventFeed {
		feedCtx, stopFeed := context.WithCancel(ctx)
		defer stopFeed()
		go func() {
			if err := b.sendEventFeed(feedCtx, world, b.partyChat); err != nil && feedCtx.Err() == nil {
				log.Printf("Event feed stopped: %v", err)
			}
		}()
	}

	tick := time.NewTicker(snapshotInterval)
	defer tick.Stop()
	lastGood := time.Now()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-combat.timer.C:
			at := uint32(time.Since(sequence.started).Milliseconds())
			if err := combat.play(world, previous, at, time.Now()); err != nil {
				return err
			}
		case <-tick.C:
			// Only advance the receiver's evidence to the start of a successful
			// read. An in-flight read or a flush after loss cannot extend it.
			sampleStart := time.Now()
			// Read the visual events before sample checks the session identity.
			// That check must also cover events read from this poll.
			events := visuals.poll(ctx, b)
			party := b.readPartyNames(ctx)
			next, err := b.sample(ctx)
			if errors.Is(err, errBuddySessionChanged) {
				return err
			}
			if err != nil {
				if b.observationOnly || time.Since(lastGood) > 6*time.Second {
					return fmt.Errorf("live buddy feed stopped: %w", err)
				}
				continue
			}
			lastGood = time.Now()
			next.actor = keepAvatarAppearance(next.actor, previous.actor)
			var chatSenders map[uint64]struct{}
			if visuals.commit(events) {
				chatSenders = events.Party.senders(party, b.session, next.actor.GUID)
			}
			if b.observationOnly {
				// During loading neither map supplies an active scene.
				current := next
				if next.pose.MapID != previous.pose.MapID {
					current = liveFrame{}
				}
				if err := world.replacePublicNames(previous, current); err != nil {
					return err
				}
			} else {
				b.publishNames(world, next, party, nil)
			}
			next = b.presentation.frame(next)
			next.visuals = next.visuals.whileLoading(world)
			transferred := next.pose.MapID != previous.pose.MapID
			if transferred {
				if b.observationOnly && world.trace {
					log.Print("Observation map transition")
				}
				if err := b.transfer(ctx, world, &next, &sequence, tick.C); err != nil {
					return err
				}
				combat.reset(next.combat)
				log.Printf("Following %s into %s", b.character.Name, maps.MapName(next.pose.MapID))
			} else {
				if b.observationOnly {
					world.equipment.replace(next)
				}
				if next.pose != previous.pose {
					at := uint32(time.Since(sequence.started).Milliseconds())
					op, body := livePoseUpdate(next.actor, previous.pose, next.pose, sequence.splineID, sequence.moveOrder, at)
					if body == nil {
						return errMissingPose
					}
					if err := world.write(op, body); err != nil {
						return err
					}
					if op == opcode.SMSGMonsterMove {
						sequence.splineID++
					} else {
						sequence.moveOrder++
					}
				}
				if next.actor != previous.actor {
					if body := liveSelfValues(next.actor); body != nil {
						if err := world.write(opcode.SMSGUpdateObject, body); err != nil {
							return err
						}
					}
				}
				if err := next.visuals.sendChanges(world, next.actor.GUID, previous.visuals); err != nil {
					return err
				}
				if err := next.ui.sendChanges(world, next.actor.GUID, previous.ui, &sequence); err != nil {
					return err
				}
				if next.states == nil {
					next.states = previous.states
				}
				if err := sendMatchStates(world, previous.states, next); err != nil {
					return err
				}
				if err := sendLiveScene(world, previous.scene, next.scene, &sequence); err != nil {
					return err
				}
				combat.add(next.combat, lastGood)
			}
			if len(chatSenders) != 0 && events.hasPartyChat() {
				if transferred {
					party = b.readPartyNames(ctx)
				}
				chatSenders, err = b.authorizePartyChat(ctx, events, party)
				if err != nil {
					return err
				}
				b.publishNames(world, next, party, chatSenders)
			}
			if err := events.send(world, chatSenders, transferred); err != nil {
				return err
			}
			if b.observationOnly && world.trace && !transferred {
				log.Printf("Observation verified %d", sampleStart.UnixNano())
			}
			previous = next
			if !visuals.partyRetryAt.IsZero() && !time.Now().Before(visuals.partyRetryAt) {
				visuals.negotiatePartyChat(ctx, b)
			}
		}
	}
}

// A transfer can expose the next map pose before its own CREATE. Keep the
// stable avatar identity until that update supplies appearance again.
func keepAvatarAppearance(current, previous ViewCharacter) ViewCharacter {
	if !current.GenderKnown && previous.GenderKnown {
		current.Gender, current.GenderKnown = previous.Gender, true
	}
	if current.NativeDisplayID == 0 {
		current.NativeDisplayID = previous.NativeDisplayID
	}
	if !current.CustomizationKnown && previous.CustomizationKnown {
		current.CustomizationKnown = true
		current.Skin, current.Face = previous.Skin, previous.Face
		current.HairStyle, current.HairColor, current.FacialHair = previous.HairStyle, previous.HairColor, previous.FacialHair
	}
	return current
}

func (b *liveBuddy) enter(world *worldWire, entry uint16, frame liveFrame, sequence *liveSequence) error {
	if err := world.write(entry, liveWorldPosition(frame.pose)); err != nil {
		return err
	}
	return b.createSelf(world, frame, sequence)
}

func (b *liveBuddy) createSelf(world *worldWire, frame liveFrame, sequence *liveSequence) error {
	if b.observationOnly {
		world.equipment.replace(frame)
	}
	if err := frame.ui.sendBeforeSelf(world); err != nil {
		return err
	}
	at := uint32(time.Since(sequence.started).Milliseconds())
	body := liveSelfCreate(frame.actor, frame.pose, at)
	if body == nil {
		return errors.New("live avatar has invalid display data or coordinates")
	}
	if err := world.write(opcode.SMSGUpdateObject, body); err != nil {
		return err
	}
	// The client leaves its avatar's active aura types uninitialized until the
	// first aura packet. A stray bit 273 (SPELL_AURA_X_RAY) then undresses every
	// other player. Send the full list, even an empty one, before any peer.
	if err := world.write(opcode.SMSGAuraUpdateAll, auraList(frame.actor.GUID, frame.ui.auras)); err != nil {
		return err
	}
	if err := frame.ui.sendForm(world, frame.actor.GUID, nil); err != nil {
		return err
	}
	if err := frame.ui.sendGroup(world, nil, sequence); err != nil {
		return err
	}
	// Keep the viewer as the same avatar for camera following. The stock
	// client relinquishes gameplay input without rooting its animation state.
	control := append(packedGUID(frame.actor.GUID), 0)
	if err := world.write(opcode.SMSGClientControlUpdate, control); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGTimeSyncReq, make([]byte, 4)); err != nil {
		return err
	}
	facing := liveFacingSpline(frame.actor, frame.pose, frame.pose, sequence.splineID)
	if err := world.write(opcode.SMSGMonsterMove, facing); err != nil {
		return err
	}
	sequence.splineID++
	if err := frame.ui.sendStand(world, frame.actor.GUID, nil); err != nil {
		return err
	}
	if err := frame.visuals.sendChanges(world, frame.actor.GUID, LiveActionVisuals{}); err != nil {
		return err
	}
	if err := sendMatchStates(world, nil, frame); err != nil {
		return err
	}
	return sendLiveScene(world, nil, frame.scene, sequence)
}

func (b *liveBuddy) transfer(ctx context.Context, world *worldWire, next *liveFrame, sequence *liveSequence, ticks <-chan time.Time) error {
	if b.observationOnly {
		world.equipment.replace(liveFrame{})
	}
	select {
	case <-world.teleportAck:
	default:
	}
	if err := world.write(opcode.SMSGTransferPending, binary.LittleEndian.AppendUint32(nil, next.pose.MapID)); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGNewWorld, liveWorldPosition(next.pose)); err != nil {
		return err
	}
	if !b.observationOnly {
		ticks = nil
	}
	if err := world.waitForWorldportWithInput(ctx, ticks, b); err != nil {
		return err
	}
	if b.observationOnly {
		// Map loading suspends rendering. Never send the pre-load scene, even
		// as the baseline for the next delta, after the viewer acknowledges.
		fresh, err := b.sample(ctx)
		if err != nil {
			return fmt.Errorf("live buddy feed stopped: %w", err)
		}
		if fresh.pose.MapID != next.pose.MapID {
			b.endObservation()
			return errors.New("live buddy feed stopped: destination changed during map load")
		}
		if err := world.replacePublicNames(liveFrame{}, fresh); err != nil {
			return err
		}
		*next = b.presentation.frame(fresh)
	}
	return b.createSelf(world, *next, sequence)
}

// worldportWait is how long the viewer may take to load the next map. Loading
// takes about 35 s at most on an idle machine and several times that on a
// loaded one, where a recorder runs at low priority beside many clients.
// WB_OBSERVER_LOAD_WAIT_SCALE (1-20, default 3) multiplies it.
func worldportWait(getenv func(string) string) time.Duration {
	scale := 3.0
	if value, err := strconv.ParseFloat(getenv("WB_OBSERVER_LOAD_WAIT_SCALE"), 64); err == nil && value >= 1 && value <= 20 {
		scale = value
	}
	return time.Duration(scale * float64(35*time.Second))
}

func (world *worldWire) waitForWorldport(ctx context.Context) error {
	return world.waitForWorldportWithInput(ctx, nil, nil)
}

func (world *worldWire) waitForWorldportWithInput(ctx context.Context, ticks <-chan time.Time, b *liveBuddy) error {
	wait := time.NewTimer(worldportWait(os.Getenv))
	defer wait.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait.C:
			return errors.New("viewer did not finish loading the next map")
		case <-world.teleportAck:
			return nil
		case <-ticks:
			// Reuse the viewer's existing sample cadence. A successful
			// identity check alone never extends picture coverage.
			id, err := b.describe(ctx)
			if err != nil || id.SessionID != b.session {
				return errBuddySessionChanged
			}
		}
	}
}
