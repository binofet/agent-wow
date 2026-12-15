package buddyactions

import (
	"context"
	"encoding/binary"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/types/known/emptypb"
)

// Releasing the spirit is irreversible. Go is the actuator: only an explicit
// ReleaseSpirit call (a Lua policy action or a human/operator command) may
// write CMSG_REPOP_REQUEST. A death, the server's death packets and timers,
// native maintenance, a legacy recovery toggle, logout or a reconnected
// session never do.
func TestNoAutomaticPathSendsRepop(t *testing.T) {
	s, f, advance := recoveryRig(t)
	ctx := context.Background()
	repops := func(stage string) {
		t.Helper()
		if n := countOpcode(f, opcode.CMSGRepopRequest); n != 0 {
			t.Fatalf("%s wrote %d CMSG_REPOP_REQUEST without an explicit release", stage, n)
		}
	}
	// The observed death itself.
	if _, err := s.EncounterObservation(ctx, &emptypb.Empty{}); err != nil {
		t.Fatal(err)
	}
	if s.recovery.state.DeathEpoch == 0 {
		t.Fatal("death was not observed", s.stateLocked())
	}
	s.Tick(ctx)
	repops("death observation")

	// Server death packets: the graveyard location and the reclaim timer.
	graveyard := binary.LittleEndian.AppendUint32(nil, 1)
	for _, v := range []float32{-4589, 1631, 92} {
		graveyard = binary.LittleEndian.AppendUint32(graveyard, math.Float32bits(v))
	}
	recoveryObserve(t, s, opcode.SMSGDeathReleaseLoc, graveyard)
	recoveryObserve(t, s, opcode.SMSGCorpseReclaimDelay, binary.LittleEndian.AppendUint32(nil, 30000))
	s.Tick(ctx)
	repops("server death packets")

	// Native maintenance past the server's own six-minute auto-release.
	for range 40 {
		advance(10 * time.Second)
		s.Tick(ctx)
		if _, err := s.EncounterObservation(ctx, &emptypb.Empty{}); err != nil {
			t.Fatal(err)
		}
	}
	repops("native maintenance over time")

	// Old compatibility toggles in both directions.
	for _, on := range []bool{true, false, true} {
		if _, err := s.Recovery(ctx, &actionsv1.ToggleRequest{Enabled: on}); err != nil {
			t.Fatal(err)
		}
		s.Tick(ctx)
	}
	repops("legacy recovery toggle")

	// Graceful logout of the dead body.
	if _, err := s.BeforeLogout(ctx, &emptypb.Empty{}); err != nil {
		t.Fatal(err)
	}
	s.Tick(ctx)
	repops("logout")

	// A reconnected session sees the same dead body and its server timers.
	r, g, later := recoveryRig(t)
	if _, err := r.EncounterObservation(ctx, &emptypb.Empty{}); err != nil {
		t.Fatal(err)
	}
	recoveryObserve(t, r, opcode.SMSGCorpseReclaimDelay, binary.LittleEndian.AppendUint32(nil, 0))
	for range 10 {
		later(time.Minute)
		r.Tick(ctx)
	}
	if n := countOpcode(g, opcode.CMSGRepopRequest); n != 0 {
		t.Fatalf("reconnected session wrote %d CMSG_REPOP_REQUEST", n)
	}

	// The explicit command remains routable and writes exactly once.
	req := &actionsv1.DeathActionRequest{SessionId: r.sessionID, SelfGuid: r.selfGUID, DeathEpoch: r.recovery.state.DeathEpoch}
	if _, err := r.ReleaseSpirit(ctx, req); err != nil {
		t.Fatal(err)
	}
	if n := countOpcode(g, opcode.CMSGRepopRequest); n != 1 {
		t.Fatalf("explicit release wrote %d", n)
	}
}

// Structural guard: the release opcode is written only by the explicit
// ReleaseSpirit primitive. The runtime names it only to match a receipt.
func TestRepopOpcodeIsWrittenOnlyByExplicitReleaseSpirit(t *testing.T) {
	root := filepath.Join("..", "..")
	allowed := map[string]int{
		filepath.Join("modules", "buddy-actions", "recovery_actions.go"): 1, // ReleaseSpirit -> deathAction
		filepath.Join("pkg", "modules", "runtime", "policy_recovery.go"): 1, // receipt matcher, no write
	}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if name := d.Name(); name == ".git" || name == "node_modules" || name == "data" || path == filepath.Join(root, "pkg", "opcode") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		n := strings.Count(string(raw), "CMSGRepopRequest")
		if n == 0 {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		if allowed[rel] != n {
			t.Errorf("%s names CMSGRepopRequest %d times; only the explicit ReleaseSpirit primitive may write it", rel, n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("recovery_actions.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(src), "s.deathAction(ctx, request, false)"); n != 1 {
		t.Fatalf("release path has %d callers; only ReleaseSpirit may release", n)
	}
	if !strings.Contains(string(src), "func (s *Service) ReleaseSpirit(ctx context.Context, request *actionsv1.DeathActionRequest) (*actionsv1.State, error) {\n\treturn s.deathAction(ctx, request, false)\n}") {
		t.Fatal("ReleaseSpirit is no longer the sole explicit release entry")
	}
}
