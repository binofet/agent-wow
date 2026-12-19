package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/agent-wow/agent-wow/internal/config"
	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/auth"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/buddyidentity"
	"github.com/agent-wow/agent-wow/pkg/char"
	"github.com/agent-wow/agent-wow/pkg/modules/discovery"
	"github.com/agent-wow/agent-wow/pkg/modules/runtime"
	"github.com/agent-wow/agent-wow/pkg/policyact"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
	"github.com/agent-wow/agent-wow/pkg/world"
	"github.com/agent-wow/agent-wow/pkg/worldrpc"
	"github.com/spf13/cobra"
)

type playSession interface {
	worldrpc.Session
	Snapshot() world.State
	Done() <-chan struct{}
	Err() error
	Close() error
}

func startCharacterPlay(ctx context.Context, realm auth.Realm, authSession *auth.Session, selector string, logger *slog.Logger, opts world.Options) (playSession, error) {
	network, cancel := context.WithTimeout(ctx, opts.EntryTimeout)
	defer cancel()
	client, err := char.Dial(network, realm, authSession)
	if err != nil {
		return nil, err
	}
	defer client.Close() // EnterWorld transfers ownership; this is then harmless.
	characters, err := client.List(network)
	if err != nil {
		return nil, err
	}
	selected, err := findCharacter(characters, selector)
	if err != nil {
		return nil, err
	}
	cancel()
	return client.EnterWorld(ctx, selected.GUID, logger, opts)
}

// Numeric character GUIDs are realm-local. Reauthentication can re-read
// a different realm selection, but it cannot transfer the capture opt-in.
func relogObserverOptions(opts world.Options, original, target auth.Realm, logger *slog.Logger) world.Options {
	if opts.ObserverLiveCapturePath != "" && (original.ID != target.ID || original.Name != target.Name || original.Address != target.Address) {
		logger.Warn("skipping live spectator capture after realm change")
		opts.ObserverLiveCapturePath = ""
		opts.ObserverLiveCaptureSeries = nil
	}
	return opts
}

func (deps characterCommands) playCommand(timeout *time.Duration) *cobra.Command {
	var moduleTimeout, policyExecutionLimit time.Duration
	var policyFile, policyObservation string
	var policyValueBytes, policySourceBytes int
	var policyContext []string
	var observerCapture, observerLiveCapture string
	var observerLiveMaxBytes int64
	var policyRecordRoot string
	var policyRecordMaxBytes int64
	var policyRecordRaw bool
	var policyRecordFull, policyRecordCodecName string
	var policyActAddress, policyActMode string
	var policyActDeadlineMs int
	var profileListen string
	command := &cobra.Command{
		Use: "play <name|guid>", Short: "Enter the world and serve a local gameplay RPC API",
		Long: `Enter the world as the selected character. This creates a persistent connection with the world server and exposes a
local RPC API for gameplay actions.`,
		Example: `  agent-wow char play Arlen
  agent-wow char play 99
  curl -H 'Content-Type: application/json' http://127.0.0.1:8086/rpc -d '{"jsonrpc":"2.0","id":2,"method":"session.logout"}'`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) (result error) {
			cmd.SilenceUsage = true
			if strings.TrimSpace(args[0]) == "" {
				return errors.New("character name or GUID must not be empty")
			}
			if *timeout <= 0 {
				return errors.New("--timeout must be greater than zero")
			}
			if moduleTimeout <= 0 {
				return errors.New("--module-timeout must be greater than zero")
			}
			observerLivePath := observerLiveCapture
			if !cmd.Flags().Changed("observer-live-capture") {
				observerLivePath = os.Getenv("AGENT_WOW_OBSERVER_LIVE_CAPTURE")
			}
			if observerCapture != "" && observerLivePath != "" {
				return errors.New("legacy and live spectator captures are mutually exclusive")
			}
			if !cmd.Flags().Changed("observer-live-capture-max-bytes") {
				if value := os.Getenv("AGENT_WOW_OBSERVER_LIVE_CAPTURE_MAX_BYTES"); value != "" {
					parsed, err := strconv.ParseInt(value, 10, 64)
					if err != nil {
						return fmt.Errorf("AGENT_WOW_OBSERVER_LIVE_CAPTURE_MAX_BYTES: %w", err)
					}
					observerLiveMaxBytes = parsed
				}
			}
			if observerLiveMaxBytes < 0 {
				return errors.New("--observer-live-capture-max-bytes must not be negative")
			}
			record, err := policyRecordOptions(policyRecordRoot, policyRecordMaxBytes, policyRecordRaw, policyRecordFull,
				cmd.Flags().Changed("policy-record"), cmd.Flags().Changed("policy-record-max-bytes"), os.Getenv)
			if err != nil {
				return err
			}
			if record != nil {
				if record.Codec, err = policyRecordCodec(policyRecordCodecName, cmd.Flags().Changed("policy-record-codec"), os.Getenv); err != nil {
					return err
				}
			}
			act, err := policyActOptions(policyActAddress, policyActMode, policyActDeadlineMs, record != nil,
				cmd.Flags().Changed("policy-act"), cmd.Flags().Changed("policy-act-mode"), os.Getenv)
			if err != nil {
				return err
			}
			profile, err := profileListenAddress(profileListen, cmd.Flags().Changed("profile-listen"), os.Getenv)
			if err != nil {
				return err
			}
			policy := config.Get().Policy
			if cmd.Flags().Changed("policy-file") {
				policy.File = policyFile
			}
			if cmd.Flags().Changed("policy-observation") {
				policy.Observation = policyObservation
			}
			if cmd.Flags().Changed("policy-context") {
				policy.Context = policyContext
			}
			if cmd.Flags().Changed("policy-execution-limit") {
				policy.ExecutionLimit = policyExecutionLimit
			}
			if cmd.Flags().Changed("policy-value-bytes") {
				policy.ValueBytes = policyValueBytes
			}
			if cmd.Flags().Changed("policy-source-bytes") {
				policy.SourceBytes = policySourceBytes
			}
			if policy.SourceBytes < 0 {
				return errors.New("--policy-source-bytes must not be negative")
			}
			if policy.ValueBytes < 0 {
				return errors.New("--policy-value-bytes must not be negative")
			}
			if policy.ExecutionLimit < 0 {
				return errors.New("--policy-execution-limit must not be negative")
			}
			var source string
			if (policy.File == "") != (policy.Observation == "") || policy.File == "" && len(policy.Context) != 0 {
				return errors.New("--policy-file and --policy-observation must be supplied together")
			}
			if owned, _ := strconv.ParseBool(os.Getenv("BUDDY_HOST_HEALING_OWNED")); owned && policy.File == "" {
				return errors.New("Lua-owned healing requires a policy file and observation feed")
			}
			if owned, _ := strconv.ParseBool(os.Getenv("BUDDY_HOST_ENCOUNTER_OWNED")); owned &&
				(policy.File == "" || policy.Observation != "encounter=buddy-actions.encounter_observation") {
				return errors.New("Lua-owned encounters require a policy file and the encounter observation feed")
			}
			if err := buddyidentity.ValidateOwnerEnvironment(); err != nil {
				return err
			}
			if policy.File != "" {
				body, err := os.ReadFile(policy.File)
				if err != nil {
					return err
				}
				source = string(body)
			}
			logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: config.Get().LogLevel}))
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if profile != "" {
				bound, stopProfiling, err := startProfiling(profile)
				if err != nil {
					return err
				}
				defer stopProfiling()
				logger.Info("profiling endpoint open", "address", bound, "cpu", "http://"+bound+"/debug/pprof/profile?seconds=30", "heap", "http://"+bound+"/debug/pprof/heap")
			}
			startup, cancel := context.WithTimeout(ctx, *timeout)
			defer cancel()
			listener, err := worldrpc.Listen(startup, worldRPCAddress())
			if err != nil {
				return err
			}
			defer listener.Close()
			registry, err := moddisc.Load(config.Get().ModuleDir)
			if err != nil {
				return err
			}
			realm, saved, err := characterTarget(startup)
			if err != nil {
				return err
			}
			cancel()
			playCtx, cancelPlay := context.WithCancel(ctx)
			defer cancelPlay()
			runtime := modrt.New(registry, nil, logger)
			entryOptions := world.Options{
				ModuleTimeout: moduleTimeout, EntryTimeout: *timeout,
				ObserverLiveCapturePath: observerLivePath, ObserverLiveCaptureLimits: observercapture.LiveLimits{TotalBytes: observerLiveMaxBytes},
			}
			if observerLivePath != "" {
				entryOptions.ObserverLiveCaptureSeries = &observercapture.LiveSeries{}
			}
			first := entryOptions
			first.Modules, first.ObserverCapturePath = runtime, observerCapture
			session, err := deps.play(playCtx, realm, saved, args[0], logger, first)
			if err != nil {
				return errors.Join(err, runtime.Close())
			}
			cancelPlay() // Startup cancellation cannot affect the transferred connection.
			// A self relog re-enters as this exact GUID, in this process, behind
			// the same RPC listener. Only the live capture follows self relogs.
			observerRealm := realm
			guid := session.Snapshot().Character.GUID
			enter := func(ctx context.Context, reauth bool) (relogBody, error) {
				target, signed := realm, saved
				if reauth {
					lookup, cancel := context.WithTimeout(ctx, *timeout)
					var err error
					target, signed, err = characterTarget(lookup)
					cancel()
					if err != nil {
						return relogBody{}, err
					}
				}
				entry, cancel := context.WithCancel(ctx)
				defer cancel()
				next := modrt.New(registry, nil, logger)
				opts := relogObserverOptions(entryOptions, observerRealm, target, logger)
				opts.Modules = next
				entered, err := deps.play(entry, target, signed, strconv.FormatUint(guid, 10), logger, opts)
				if err != nil {
					return relogBody{}, errors.Join(err, next.Close())
				}
				if got := entered.Snapshot().Character.GUID; got != guid {
					return relogBody{}, errors.Join(fmt.Errorf("re-entered as GUID %d, not %d", got, guid), entered.Close())
				}
				realm, saved = target, signed
				return relogBody{session: entered, runtime: next}, nil
			}
			attach := func(_ context.Context, next relogRuntime, capture modrt.PolicyCapture, restore bool) error {
				manager, ok := next.(*modrt.Manager)
				if !ok {
					return errors.New("unexpected module runtime")
				}
				if record != nil {
					manager.SetPolicyRecord(*record)
				}
				if act != nil {
					manager.SetPolicyAct(*act)
				}
				options := capture.Options
				if restore {
					options.Restore = &behavior.SessionRestore{Checkpoint: capture.Checkpoint, FromSessionID: capture.SessionID}
				}
				// The policy lives as long as the command, as at startup.
				return manager.StartObservedPolicyWithOptions(ctx, capture.Source, policy.Observation, options, policy.Context...)
			}
			served := newRelogSession(relogBody{session: session, runtime: runtime}, relogHooks{enter: enter, attach: attach}, logger)
			defer func() { result = errors.Join(result, served.Close()) }()
			if policy.File != "" {
				if record != nil {
					runtime.SetPolicyRecord(*record)
				}
				if act != nil {
					runtime.SetPolicyAct(*act)
				}
				if err := runtime.StartObservedPolicyWithOptions(ctx, source, policy.Observation, behavior.SessionOptions{ExecutionLimit: policy.ExecutionLimit, ValueBytes: policy.ValueBytes, SourceBytes: policy.SourceBytes}, policy.Context...); err != nil {
					return err
				}
			}
			return servePlay(ctx, listener, served, logger, policy.SourceBytes)
		},
	}
	command.Flags().DurationVar(&moduleTimeout, "module-timeout", 2*time.Minute, "Timeout for starting all enabled modules")
	command.Flags().IntVar(&policyValueBytes, "policy-value-bytes", 0, "JSON bytes per persistent observation or checkpoint (0 uses 8 MiB)")
	command.Flags().IntVar(&policySourceBytes, "policy-source-bytes", 0, "Lua source bytes for initial load and every same-session reload (0 uses 8 MiB)")
	command.Flags().DurationVar(&policyExecutionLimit, "policy-execution-limit", 0, "Timeout per persistent Lua callback (0 uses the default execution budget)")
	command.Flags().StringVar(&policyFile, "policy-file", "", "Lua source for this character session")
	command.Flags().StringVar(&policyObservation, "policy-observation", "", "Reflected read feed as phase=module.alias")
	command.Flags().StringSliceVar(&policyContext, "policy-context", nil, "Additional reflected reads for the same Lua decision, as phase=module.alias")
	command.Flags().StringVar(&observerCapture, "observer-capture", "", "Record world packets and own movement to a new private file for local spectator playback")
	command.Flags().StringVar(&observerLiveCapture, "observer-live-capture", "", "Stream world frames and own movement to a new private local file (env: AGENT_WOW_OBSERVER_LIVE_CAPTURE)")
	command.Flags().Int64Var(&observerLiveMaxBytes, "observer-live-capture-max-bytes", 0,
		"Total bytes across all 64 MiB segments and self relogs, 0 uses 1 GiB (env: AGENT_WOW_OBSERVER_LIVE_CAPTURE_MAX_BYTES)")
	command.Flags().StringVar(&policyRecordRoot, "policy-record", "", "Record policy training rows (observation, action, outcome) under this private directory; off when empty (env: AGENT_WOW_POLICY_RECORD)")
	command.Flags().Int64Var(&policyRecordMaxBytes, "policy-record-max-bytes", 0,
		"Compressed byte budget for this character's recordings; no new episode starts once it is reached; 0 uses 2 GiB (env: AGENT_WOW_POLICY_RECORD_MAX_BYTES)")
	command.Flags().BoolVar(&policyRecordRaw, "policy-record-raw", true, "Also record every raw policy event, which exact replay needs")
	command.Flags().StringVar(&policyRecordCodecName, "policy-record-codec", "gzip", "Compression of recorded segments: gzip or zstd; zstd files are several times smaller (env: AGENT_WOW_POLICY_RECORD_CODEC)")
	command.Flags().StringVar(&policyRecordFull, "policy-record-full", "stop", "At the byte budget: stop (finish the open episode, start no new one) or drop-oldest (delete the oldest whole episodes to make room)")
	command.Flags().StringVar(&policyActAddress, "policy-act", "", "Attach an out-of-process policy at unix:/path or host:port; needs --policy-record; off when empty (env: AGENT_WOW_POLICY_ACT)")
	command.Flags().StringVar(&policyActMode, "policy-act-mode", "shadow", "shadow: record the attached policy's actions and never send them; control: send them, with the Lua decision as fallback (env: AGENT_WOW_POLICY_ACT_MODE)")
	command.Flags().StringVar(&profileListen, "profile-listen", "", "Serve Go CPU and heap profiles (pprof) on this loopback address, such as 127.0.0.1:6190; off when empty (env: AGENT_WOW_PROFILE_LISTEN)")
	command.Flags().IntVar(&policyActDeadlineMs, "policy-act-deadline-ms", 100, "In control mode, how long a tick waits for the attached policy before the Lua decision is used")
	command.MarkFlagsMutuallyExclusive("observer-capture", "observer-live-capture")
	return command
}

func worldRPCAddress() string {
	server := config.Get().WorldRPC
	return net.JoinHostPort(server.Host, strconv.Itoa(server.Port))
}

func servePlay(ctx context.Context, listener net.Listener, session playSession, logger *slog.Logger, sourceBytes int) error {
	select {
	case <-session.Done():
		if err := session.Err(); err != nil {
			return err
		}
		return errors.New("gameplay session ended before RPC startup")
	default:
	}
	handler, err := worldrpc.HandlerWithSourceLimit(session, sourceBytes)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 35 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10, ErrorLog: slog.NewLogLogger(logger.With("component", "rpc").Handler(), slog.LevelError)}
	serving := make(chan error, 1)
	stopped := make(chan struct{})
	go func() { defer close(stopped); serving <- server.Serve(listener) }()
	defer func() { _ = server.Close(); <-stopped }()
	state := session.Snapshot()
	if state.Status == world.Closed || state.Status == world.Failed {
		return errors.New("gameplay session ended before RPC readiness")
	}
	logger.Info("world session ready",
		"event", "ready",
		"rpc_url", "http://"+listener.Addr().String()+"/rpc",
		"pid", os.Getpid(),
		slog.Group("realm", "id", state.Realm.ID, "name", state.Realm.Name),
		slog.Group("character", "guid", strconv.FormatUint(state.Character.GUID, 10), "name", state.Character.Name),
	)
	var result error
	select {
	case <-ctx.Done():
		logout, cancel := context.WithTimeout(context.Background(), 31*time.Second)
		result = session.Logout(logout)
		cancel()
		if result != nil {
			_ = session.Close()
		}
	case <-session.Done():
		result = session.Err()
	case err := <-serving:
		result = fmt.Errorf("RPC server stopped: %w", err)
		_ = session.Close()
	}
	// Shutdown closes the listener but waits for in-flight handlers, ensuring a
	// confirmed logout response is written before the process exits.
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(drain); err != nil {
		result = errors.Join(result, fmt.Errorf("drain RPC responses: %w", err))
	}
	return result
}

// policyRecordOptions resolves the recording flags and their environment
// fallbacks. It returns nil when recording is off.
func policyRecordOptions(root string, maxBytes int64, raw bool, full string, rootSet, maxSet bool, env func(string) string) (*policyrecord.Options, error) {
	if !rootSet {
		root = env("AGENT_WOW_POLICY_RECORD")
	}
	if !maxSet {
		if value := env("AGENT_WOW_POLICY_RECORD_MAX_BYTES"); value != "" {
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("AGENT_WOW_POLICY_RECORD_MAX_BYTES: %w", err)
			}
			maxBytes = parsed
		}
	}
	if full != "stop" && full != "drop-oldest" {
		return nil, errors.New("--policy-record-full must be stop or drop-oldest")
	}
	if maxBytes < 0 {
		return nil, errors.New("--policy-record-max-bytes must not be negative")
	}
	if root == "" {
		return nil, nil
	}
	return &policyrecord.Options{Root: root, MaxBytes: maxBytes, Raw: raw, DropOldest: full == "drop-oldest"}, nil
}

// policyRecordCodec resolves the segment compression of a recording. gzip
// stays the default; zstd has to be asked for.
func policyRecordCodec(value string, set bool, env func(string) string) (string, error) {
	if !set {
		if named := env("AGENT_WOW_POLICY_RECORD_CODEC"); named != "" {
			value = named
		}
	}
	if value != "gzip" && value != "zstd" {
		return "", fmt.Errorf("--policy-record-codec must be gzip or zstd, not %q", value)
	}
	return value, nil
}

// policyActOptions resolves the policy socket flags. It returns nil when no
// policy is attached. Control is never the default: it must be asked for.
func policyActOptions(address, mode string, deadlineMs int, recording, addressSet, modeSet bool, env func(string) string) (*modrt.PolicyActOptions, error) {
	if !addressSet {
		address = env("AGENT_WOW_POLICY_ACT")
	}
	if !modeSet {
		if value := env("AGENT_WOW_POLICY_ACT_MODE"); value != "" {
			mode = value
		}
	}
	if mode != policyact.ModeShadow && mode != policyact.ModeControl {
		return nil, errors.New("--policy-act-mode must be shadow or control")
	}
	if deadlineMs <= 0 || deadlineMs > 200 {
		return nil, errors.New("--policy-act-deadline-ms must be between 1 and 200")
	}
	if address == "" {
		return nil, nil
	}
	if _, _, err := policyact.SplitAddress(address); err != nil {
		return nil, err
	}
	if !recording {
		return nil, errors.New("--policy-act requires --policy-record: an attached policy is always recorded")
	}
	return &modrt.PolicyActOptions{Address: address, Mode: mode, Deadline: time.Duration(deadlineMs) * time.Millisecond}, nil
}
