package main

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
	"crypto/rc4"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

type worldWire struct {
	net.Conn
	send, recv  *rc4.Cipher
	writeMu     sync.Mutex
	namesMu     sync.RWMutex
	liveNames   map[uint64]ViewCharacter
	creatures   map[uint64]visibleCreature
	followNames *followRosterNames
	recorded    recordedQueryCache
	equipment   visibleEquipment
	trace       bool
	keepOpen    bool
	teleportAck chan struct{}
	worldLoaded atomic.Bool // The stock interface has handled PLAYER_ENTERING_WORLD.
	// Set while packets are relayed.
	questions   *openQuestions
	navScene    *navigationScene
	navContext  context.Context
	wireCapture *observercapture.Recorder
}

var errInvalidViewerPacketSize = errors.New("invalid local viewer packet size")

func (p *worldWire) read() (uint32, []byte, error) {
	var header [6]byte
	if _, err := io.ReadFull(p.Conn, header[:]); err != nil {
		return 0, nil, err
	}
	if p.recv != nil {
		p.recv.XORKeyStream(header[:], header[:])
	}
	size := int(binary.BigEndian.Uint16(header[:2]))
	if size < 4 || size > 10240 {
		return 0, nil, errInvalidViewerPacketSize
	}
	body := make([]byte, size-4)
	if _, err := io.ReadFull(p.Conn, body); err != nil {
		return 0, nil, err
	}
	op := binary.LittleEndian.Uint32(header[2:])
	p.questions.ask(op, body)
	if p.trace {
		log.Printf("viewer → replay %s (%#x)", opcode.WorldName(op), op)
	}
	return op, body, nil
}

func worldHeader(op uint16, size int) []byte {
	header := make([]byte, 0, 5)
	if size > 0x7fff {
		header = append(header, 0x80|byte(size>>16))
	}
	header = append(header, byte(size>>8), byte(size))
	return binary.LittleEndian.AppendUint16(header, op)
}

func (p *worldWire) write(op uint16, body []byte) error {
	size := len(body) + 2
	if size > worldconn.MaxPacketSize {
		return errors.New("playback packet exceeds the supported size")
	}
	header := worldHeader(op, size)
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := p.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if p.send != nil {
		p.send.XORKeyStream(header, header)
	}
	if p.trace {
		log.Printf("replay → viewer %s (%#x)", opcode.WorldName(uint32(op)), op)
	}
	if err := writeFull(p.Conn, header); err != nil {
		return err
	}
	if err := writeFull(p.Conn, body); err != nil {
		return err
	}
	p.questions.answered(op, body)
	// The write lock gives capture the same packet order as the wire. Save
	// only successful writes using the original clear opcode and body.
	if p.wireCapture != nil {
		p.wireCapture.SyntheticServer(op, body)
	}
	return nil
}

// A source control return or an own near teleport can enable local movement.
// Keep both the triggering packet and the local control-off frame serialized.
func (p *worldWire) writeThenDisableLocalInput(op uint16, original []byte, mover uint64) error {
	if len(original)+2 > worldconn.MaxPacketSize {
		return errors.New("playback packet exceeds the supported size")
	}
	off := append(packedGUID(mover), 0)
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if err := p.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	first := worldHeader(op, len(original)+2)
	second := worldHeader(opcode.SMSGClientControlUpdate, len(off)+2)
	if p.send != nil {
		p.send.XORKeyStream(first, first)
		p.send.XORKeyStream(second, second)
	}
	if p.trace {
		log.Printf("replay → viewer %s (%#x)", opcode.WorldName(uint32(op)), op)
		log.Print("replay → viewer SMSG_CLIENT_CONTROL_UPDATE (local input off)")
	}
	packet := append(first, original...)
	packet = append(packet, second...)
	return writeFull(p.Conn, append(packet, off...))
}

func (s *playbackServer) serveWorld(ctx context.Context, conn net.Conn) (retErr error) {
	world := &worldWire{Conn: conn, trace: s.trace, keepOpen: s.keepOpen, teleportAck: make(chan struct{}, 1)}
	if follow, ok := s.recording.(*followCapture); ok {
		world.followNames = &followRosterNames{self: follow.character}
	}
	if buddy, ok := s.recording.(*liveBuddy); ok && buddy.packets {
		world.questions = &openQuestions{}
	}
	if err := world.SetReadDeadline(time.Now().Add(2 * time.Minute)); err != nil {
		return err
	}
	if err := s.authenticateWorld(world); err != nil {
		return err
	}
	if navigation, ok := s.recording.(navigationScene); ok {
		world.navScene = &navigation
	}
	if err := s.selectCharacter(world); err != nil {
		return err
	}
	if err := world.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	if buddy, ok := s.recording.(*liveBuddy); ok && buddy.wireCapturePath != "" {
		character := buddy.selectionCharacter()
		pose := buddy.initial.pose
		selection := observercapture.SyntheticSelection{
			Race: character.Race, Class: character.Class, Gender: character.Gender, Level: character.Level,
			Skin: character.Skin, Face: character.Face, HairStyle: character.HairStyle, HairColor: character.HairColor,
			FacialHair: character.FacialHair, CustomizationKnown: character.CustomizationKnown, ZoneID: character.ZoneID,
			MapID: pose.MapID, X: pose.X, Y: pose.Y, Z: pose.Z, Orientation: pose.Orientation,
		}
		recorder, err := observercapture.CreateSynthetic(buddy.wireCapturePath, character.GUID, character.Name, viewerRevision(), selection)
		if err != nil {
			return err
		}
		world.wireCapture = recorder
		serverContext := ctx
		defer func() {
			finishSyntheticWorldCapture(log.Default(), recorder, retErr, serverContext.Err() != nil)
		}()
	}
	return s.playWorld(ctx, world)
}

func (s *playbackServer) playWorld(ctx context.Context, world *worldWire) error {
	parent := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	ctx = context.WithValue(ctx, followParentContextKey{}, parent)
	defer cancel(nil)
	world.navContext = ctx
	playback := make(chan error, 1)
	go func() {
		err := s.recording.send(ctx, world)
		playback <- err
		if err != nil && ctx.Err() == nil {
			_ = world.Close()
		}
	}()
	err := followSocketWriteError(ctx, receiveViewer(world))
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
		cancel(errObservedViewerDisconnected)
	} else {
		cancel(err)
	}
	sendErr := <-playback
	if sendErr != nil && !errors.Is(sendErr, context.Canceled) && !errors.Is(sendErr, net.ErrClosed) &&
		!errors.Is(sendErr, errObservedViewerDisconnected) {
		return sendErr
	}
	return err
}

func finishSyntheticWorldCapture(logger *log.Logger, recorder *observercapture.Recorder, transportErr error, stopping bool) {
	cleanStop := transportErr == nil || errors.Is(transportErr, io.EOF) || stopping && errors.Is(transportErr, net.ErrClosed)
	if err := recorder.Finish(cleanStop); err != nil {
		// The listener suppresses normal transport teardown errors. Capture
		// failures need their own report, including on explicit operator stop.
		logger.Printf("viewer wire capture: %v", err)
	}
}

func viewerRevision() string {
	var revision string
	clean := false
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				clean = setting.Value == "false"
			}
		}
	}
	if clean {
		return revision
	}
	return ""
}

func (s *playbackServer) authenticateWorld(world *worldWire) error {
	challenge := make([]byte, 40)
	challenge[0] = 1
	if _, err := rand.Read(challenge[4:]); err != nil {
		return err
	}
	if err := world.write(opcode.SMSGAuthChallenge, challenge); err != nil {
		return err
	}
	op, body, err := world.read()
	if err != nil {
		return err
	}
	const accountAt = 8
	if op != opcode.CMSGAuthSession || len(body) < accountAt+len(observerAccount)+1+48 ||
		binary.LittleEndian.Uint32(body) != clientBuild {
		return errors.New("unexpected playback world authentication")
	}
	account, proof, found := bytes.Cut(body[accountAt:], []byte{0})
	if !found || string(account) != observerAccount || len(proof) < 48 {
		return errors.New("only the synthetic observer may connect to playback")
	}
	key, ok := s.currentKey()
	if !ok {
		return errors.New("observer must authenticate with the local login port")
	}
	expected := hashParts(account, []byte{0, 0, 0, 0}, proof[4:8], challenge[4:8], key[:])
	if subtle.ConstantTimeCompare(proof[28:48], expected) != 1 {
		return errors.New("invalid playback world proof")
	}
	world.send = worldconn.HeaderCipher(key, false)
	world.recv = worldconn.HeaderCipher(key, true)
	addons, err := addonResponse(proof[48:])
	if err != nil {
		return err
	}
	for _, response := range []struct {
		op   uint16
		body []byte
	}{
		{opcode.SMSGAuthResponse, []byte{0x0c, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2}},
		{opcode.SMSGAddonInfo, addons},
		{opcode.SMSGClientcacheVersion, make([]byte, 4)},
		{opcode.SMSGTutorialFlags, bytes.Repeat([]byte{0xff}, 32)},
	} {
		if err := world.write(response.op, response.body); err != nil {
			return err
		}
	}
	return nil
}

func addonResponse(body []byte) ([]byte, error) {
	if len(body) < 4 || binary.LittleEndian.Uint32(body) == 0 {
		return make([]byte, 4), nil // no banned add-ons
	}
	const maxAddonBytes = 1 << 20
	size := binary.LittleEndian.Uint32(body)
	if size < 8 || size > maxAddonBytes {
		return nil, errors.New("invalid viewer add-on list size")
	}
	reader, err := zlib.NewReader(bytes.NewReader(body[4:]))
	if err != nil {
		return nil, errors.New("invalid compressed viewer add-on list")
	}
	defer reader.Close()
	list, err := io.ReadAll(io.LimitReader(reader, int64(size)+1))
	if err != nil || uint32(len(list)) != size {
		return nil, errors.New("invalid viewer add-on list")
	}
	count := binary.LittleEndian.Uint32(list)
	list = list[4:]
	if uint64(count)*10+4 > uint64(len(list)) {
		return nil, errors.New("invalid viewer add-on count")
	}
	reply := make([]byte, 0, count*3+4)
	for range count {
		_, fields, found := bytes.Cut(list, []byte{0})
		if !found || len(fields) < 9 {
			return nil, errors.New("truncated viewer add-on")
		}
		reply = append(reply, 2, 0, 0) // enabled, no per-add-on key, no URL
		list = fields[9:]
	}
	if len(list) != 4 {
		return nil, errors.New("invalid viewer add-on list trailer")
	}
	return append(reply, 0, 0, 0, 0), nil
}

func (s *playbackServer) selectCharacter(world *worldWire) error {
	for {
		op, body, err := world.read()
		if err != nil {
			return err
		}
		switch op {
		case opcode.CMSGCharEnum:
			err = world.write(opcode.SMSGCharEnum, s.recording.characterList())
		case opcode.CMSGPlayerLogin:
			if len(body) != 8 || binary.LittleEndian.Uint64(body) != s.recording.characterGUID() {
				return errors.New("viewer selected a character outside the observed session")
			}
			return nil
		default:
			_, err = handleViewerRequest(world, op, body)
		}
		if err != nil {
			return err
		}
	}
}

func receiveViewer(world *worldWire) error {
	for {
		op, body, err := world.read()
		if err != nil {
			return err
		}
		done, err := handleViewerRequest(world, op, body)
		if done || err != nil {
			return err
		}
	}
}

func handleViewerRequest(world *worldWire, op uint32, body []byte) (bool, error) {
	if world.navScene != nil && world.trace {
		world.navScene.traceMovement(op, body)
	}
	if op == opcode.CMSGNameQuery && world.followNames != nil {
		return false, world.followNameQuery(body)
	}
	// A minion's old answer is no good after it was called anew; petNameQuery
	// takes only the name from it.
	if reply, payload, ok := world.recorded.lookup(op, body); ok && op != opcode.CMSGPetNameQuery {
		return false, world.write(reply, payload)
	}
	switch op {
	case opcode.CMSGCreatureQuery:
		if world.questions != nil {
			if done, err := world.namedCreatureQuery(body); done || err != nil {
				return false, err
			}
		}
		return false, world.visibleCreatureQuery(body)
	case opcode.CMSGPetNameQuery:
		return false, world.petNameQuery(body)
	case opcode.CMSGItemQuerySingle:
		return false, world.visibleItemQuery(body)
	case opcode.CMSGRequestRaidInfo:
		world.worldLoaded.Store(true)
	case opcode.MSGMoveWorldportAck:
		if len(body) == 0 {
			select {
			case world.teleportAck <- struct{}{}:
			default:
			}
		}
	case opcode.CMSGPing:
		if len(body) == 8 {
			return false, world.write(opcode.SMSGPong, body[:4])
		}
	case opcode.CMSGRealmSplit:
		if len(body) == 4 {
			reply := append(append([]byte(nil), body...), 0, 0, 0, 0)
			return false, world.write(opcode.SMSGRealmSplit, append(reply, "01/01/01\x00"...))
		}
	case opcode.CMSGReadyForAccountDataTimes:
		if len(body) == 0 {
			var mask uint32
			if world.navScene != nil {
				mask = 0x15
			}
			return false, world.write(opcode.SMSGAccountDataTimes, viewerAccountDataTimes(mask))
		}
	case opcode.CMSGMessagechat:
		if world.navScene != nil && world.navContext != nil {
			_, err := world.navScene.wire.handle(world.navContext, body, world)
			return false, err
		}
	case opcode.CMSGNameQuery:
		if world.navScene != nil && world.navContext != nil {
			_, err := world.navScene.wire.nameQuery(body, world)
			return false, err
		}
		return false, world.liveNameQuery(body)
	case opcode.CMSGLogoutRequest:
		if world.keepOpen {
			// Idle logout requests must not interrupt local playback. A
			// refusal response makes the stock client repeat the request.
			return false, nil
		}
		if err := world.write(opcode.SMSGLogoutResponse, []byte{0, 0, 0, 0, 1}); err != nil {
			return true, err
		}
		return true, world.write(opcode.SMSGLogoutComplete, nil)
	}
	// Gameplay input is consumed locally. There is no upstream connection.
	return false, nil
}

func viewerAccountDataTimes(mask uint32) []byte {
	reply := binary.LittleEndian.AppendUint32(nil, uint32(time.Now().Unix()))
	reply = binary.LittleEndian.AppendUint32(append(reply, 1), mask)
	for i := uint32(0); i < 8; i++ {
		if mask&(1<<i) != 0 {
			reply = binary.LittleEndian.AppendUint32(reply, 0)
		}
	}
	return reply
}

func (c *capture) characterGUID() uint64 { return c.GUID }

func (c *capture) characterList() []byte {
	if c.Selection != nil {
		character, pose := c.selectionCharacter()
		return liveCharacterList(character, pose)
	}
	entry := c.Packets[0].Payload
	body := binary.LittleEndian.AppendUint64([]byte{1}, c.GUID)
	body = append(body, c.Name...)
	body = append(body, 0)
	// Human warrior is a placeholder for the selection screen. The recorded
	// self create object controls the actual model and equipment in the world.
	tail := make([]byte, 261)
	tail[0], tail[1], tail[8] = 1, 1, 1
	binary.LittleEndian.PutUint32(tail[9:], 12) // Elwynn Forest, for the selection screen.
	copy(tail[13:29], entry[:16])               // map and XYZ
	return append(body, tail...)
}
