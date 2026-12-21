// observer-replay shows a recording or a live buddy in a local 3.3.5a client.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const observerAccount = "OBSERVER"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "observation-input" {
		if err := serveObservationInput(os.Args[2:]); err != nil {
			log.Fatal(err)
		}
		return
	}
	capturePath := flag.String("capture", "", "path to an observer packet recording (a readable partial capture can also play)")
	follow := flag.Bool("follow-capture", false, "follow a private session-start world stream written by char play --observer-live-capture")
	wireCapturePath := flag.String("capture-viewer-wire", "", "save the live spectator's public synthetic world packets to a new local replay file")
	buddyPort := flag.Int("buddy-rpc-port", 0, "read-only live source on the given loopback buddy RPC port")
	observationOnly := flag.Bool("observation-only", false, "require a filtered observation input with an explicit session and player GUID")
	viewerWatch := flag.Int("viewer-watch-fd", -1, "inherited Linux epoll descriptor for one selected observation viewer")
	buddyName := flag.String("buddy-name", "", "character name to show for the live source")
	buddyGUID := flag.Uint64("buddy-guid", 1, "expected character GUID at the live source")
	buddySessionID := flag.String("buddy-session", "", "require this exact live buddy session at startup")
	buddyGender := flag.String("buddy-gender", "", "fallback avatar gender if the live source does not report it: male or female")
	listenIP := flag.String("listen-ip", "127.0.0.1", "IPv4 loopback address for auth and world listeners")
	authPort := flag.Int("auth-port", 3724, "local client login port")
	worldPort := flag.Int("world-port", 18085, "local playback realm port")
	trace := flag.Bool("trace", false, "log viewer opcodes without packet bodies")
	keepOpen := flag.Bool("keep-open", false, "keep the local viewer in world when it requests logout during recording")
	gear := flag.String("gear", "normal", "live viewer presentation only: normal observed gear or hide")
	enchants := flag.String("enchants", "normal", "live viewer presentation only: normal observed enchantments or hide")
	presentationPath := flag.String("presentation", "", "live viewer-only JSON version 1: players keyed by GUID with gear/enchants modes and slots keyed 0..18 with entryId/packedEnchantment overrides")
	partyChat := flag.Bool("party-chat", false, "show newly observed messages from the watched character's current party")
	eventFeed := flag.Bool("event-feed", false, "show the watched character's chat, whispers, system messages, loot rolls, loot and money in the viewer chat frame")
	navigation := registerNavigationFlags()
	flag.Parse()
	if *viewerWatch != -1 && (*viewerWatch < 3 || !*observationOnly || !*trace) {
		log.Fatal("--viewer-watch-fd requires an inherited descriptor and traced observation-only playback")
	}
	if *observationOnly {
		var explicitGUID bool
		flag.Visit(func(f *flag.Flag) { explicitGUID = explicitGUID || f.Name == "buddy-guid" })
		if !explicitGUID || *buddyPort == 0 || *buddySessionID == "" || *buddySessionID == "auto" ||
			strings.TrimSpace(*buddySessionID) != *buddySessionID || *partyChat || *eventFeed ||
			*capturePath != "" || *follow || *wireCapturePath != "" || navigation.requested() {
			log.Fatal("--observation-only requires a filtered port, explicit session and GUID, without feeds or captures")
		}
	}
	presentation, err := loadPresentation(*gear, *enchants, *presentationPath)
	if err != nil {
		log.Fatal(err)
	}
	if (*follow || *buddyPort == 0) && (*gear != "normal" || *enchants != "normal" || *presentationPath != "") {
		log.Fatal("presentation settings require a live buddy viewer")
	}
	if *partyChat && *buddyPort == 0 {
		log.Fatal("--party-chat requires a live buddy viewer")
	}
	if *eventFeed && *buddyPort == 0 {
		log.Fatal("--event-feed requires --buddy-rpc-port")
	}
	if *wireCapturePath != "" && (*buddyPort == 0 || *capturePath != "") {
		log.Fatal("--capture-viewer-wire requires a live buddy viewer")
	}
	if *presentationPath != "" || *gear != "normal" || *enchants != "normal" {
		log.Print("Viewer presentation overrides enabled; source observations and real equipment remain unchanged")
	}
	signals := []os.Signal{os.Interrupt}
	if *wireCapturePath != "" || *follow {
		signals = append(signals, syscall.SIGTERM)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), signals...)
	defer cancel()
	if navigation.requested() {
		if *capturePath != "" || *follow || *buddyPort != 0 || *buddySessionID != "" || flag.NArg() != 0 {
			log.Fatal("navigation workbench requires its own synthetic viewer session")
		}
		if err := navigation.run(ctx, *listenIP, *authPort, *worldPort, *trace, *keepOpen); err != nil {
			log.Fatal(err)
		}
		return
	}
	if *follow && (*capturePath == "" || (*buddyPort != 0) != (*partyChat || *eventFeed)) {
		log.Fatal("--follow-capture requires --capture; supply --buddy-rpc-port only with --party-chat or --event-feed")
	}
	if *follow && !*partyChat && !*eventFeed && *buddySessionID == "" {
		log.Fatal("--follow-capture requires --buddy-session or a scoped --party-chat binding")
	}
	if !*follow && ((*capturePath == "") == (*buddyPort == 0) || *buddySessionID != "" && *buddyPort == 0) || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	var gender uint8
	switch *buddyGender {
	case "", "male":
	case "female":
		gender = 1
	default:
		log.Fatal("--buddy-gender must be male or female")
	}
	profile := ViewCharacter{GUID: *buddyGUID, Name: *buddyName, Gender: gender}
	if *follow {
		feed, err := openFollowCapture(ctx, *capturePath, profile, *buddySessionID)
		if err != nil {
			log.Fatal(err)
		}
		defer func() { _ = feed.close() }()
		realmName := "Buddy Live"
		if *partyChat || *eventFeed {
			feed.party, err = bindLiveBuddy(ctx, *buddyPort, feed.character)
			if err != nil {
				log.Fatal(err)
			}
			if feed.party.session != feed.session {
				log.Fatal("live buddy Core session does not match the observed packet capture")
			}
			feed.party.partyChat, feed.party.eventFeed = *partyChat, *eventFeed
			if *partyChat {
				realmName = "Buddy Live (Party Chat)"
			}
		}
		if err := serveFollowCapture(ctx, feed, realmName, *listenIP, *authPort, *worldPort, *trace, *keepOpen); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(ctx, *capturePath, *buddyPort, *buddySessionID, *observationOnly, profile, *listenIP, *authPort, *worldPort, *trace, *keepOpen, presentation, *partyChat, *eventFeed, *wireCapturePath, *viewerWatch); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, path string, buddyPort int, expectedSessionID string, observationOnly bool, profile ViewCharacter, listenIP string, authPort, worldPort int, trace, keepOpen bool, presentation viewPresentation, partyChat, eventFeed bool, wireCapturePath string, viewerWatch int) error {
	var scene observerScene
	realmName := "Buddy Playback"
	if buddyPort != 0 {
		buddy, err := openLiveBuddy(ctx, buddyPort, profile, expectedSessionID, observationOnly)
		if err != nil {
			return fmt.Errorf("bind live buddy: %w", err)
		}
		if buddy.observationOnly && (partyChat || eventFeed || wireCapturePath != "") {
			return errors.New("observation input requires --buddy-session and a scene-only viewer")
		}
		buddy.presentation = presentation
		buddy.partyChat = partyChat
		buddy.eventFeed = eventFeed
		buddy.wireCapturePath = wireCapturePath
		scene, realmName = buddy, "Buddy Live"
		if partyChat {
			realmName = "Buddy Live (Party Chat)"
		}
	} else {
		recording, err := loadCapture(path)
		if err != nil {
			return err
		}
		if !recording.Complete {
			fmt.Fprintln(os.Stderr, "Capture is incomplete. Playing the recorded prefix.")
		}
		scene = recording
	}
	return serveObserver(ctx, scene, realmName, listenIP, authPort, worldPort, trace, keepOpen, viewerWatch)
}

func serveObserver(ctx context.Context, scene observerScene, realmName, listenIP string, authPort, worldPort int, trace, keepOpen bool, viewerWatch int) error {
	var secret [8]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return err
	}
	login, err := listenLocalAt(listenIP, authPort)
	if err != nil {
		return fmt.Errorf("login listener: %w", err)
	}
	defer login.Close()
	world, err := listenLocalAt(listenIP, worldPort)
	if err != nil {
		return fmt.Errorf("playback listener: %w", err)
	}
	defer world.Close()
	state := &playbackServer{
		recording:    scene,
		password:     strings.ToUpper(hex.EncodeToString(secret[:])),
		worldAddress: world.Addr().String(),
		realmName:    realmName,
		trace:        trace,
		keepOpen:     keepOpen,
	}
	fmt.Printf("Loopback login %s, playback %s\nAccount %s, one-run password %s\n",
		login.Addr(), world.Addr(), observerAccount, state.password)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var listeners sync.WaitGroup
	listeners.Go(func() { acceptLocal(ctx, login, state.serveLogin) })
	if viewerWatch >= 0 {
		// This take has exactly one world connection. Even a clean EOF ends
		// it. Never admit a successor using the previous scene's evidence.
		err := serveWatchedWorld(ctx, viewerWatch, world, state.serveWorld)
		cancel()
		listeners.Wait()
		return err
	}
	listeners.Go(func() { acceptLocal(ctx, world, state.serveWorld) })
	listeners.Wait()
	return nil
}

func listenLocal(port int) (net.Listener, error) {
	return listenLocalAt("127.0.0.1", port)
}

func listenLocalAt(address string, port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, errors.New("port must be between 0 and 65535")
	}
	ip := net.ParseIP(address)
	if ip == nil || ip.To4() == nil || !ip.IsLoopback() {
		return nil, errors.New("viewer listeners require a numeric IPv4 loopback address")
	}
	return net.Listen("tcp4", net.JoinHostPort(ip.To4().String(), strconv.Itoa(port)))
}

func acceptLocal(ctx context.Context, listener net.Listener, handle func(context.Context, net.Conn) error) {
	stop := context.AfterFunc(ctx, func() { _ = listener.Close() })
	defer stop()
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		closeConnection := context.AfterFunc(ctx, func() { _ = conn.Close() })
		err = handle(ctx, conn)
		closeConnection()
		_ = conn.Close()
		if err != nil && ctx.Err() == nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
			log.Printf("viewer connection: %v", err)
		}
	}
}

type observerScene interface {
	characterGUID() uint64
	characterList() []byte
	send(context.Context, *worldWire) error
}

type playbackServer struct {
	recording    observerScene
	password     string
	worldAddress string
	realmName    string
	trace        bool
	keepOpen     bool

	mu        sync.Mutex
	key       [40]byte
	keyExpiry time.Time
}

func (s *playbackServer) setKey(key [40]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.key = key
	s.keyExpiry = time.Now().Add(15 * time.Minute)
}

func (s *playbackServer) currentKey() ([40]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.key, time.Now().Before(s.keyExpiry)
}
