package buddyguild

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
	"sync"
	"time"

	guildv1 "github.com/agent-wow/agent-wow/modules/buddy-guild/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type queryResult struct {
	payload []byte
	err     error
}
type query struct {
	opcode uint32
	guild  uint32
	scope  *modv1.TransportScope
	reply  chan queryResult
}
type attempt struct {
	op           *guildv1.Operation
	scope        *modv1.TransportScope
	expectedRank *guildv1.Rank
	entered      bool
}
type Service struct {
	guildv1.UnimplementedBuddyGuildServer
	session modv1.SessionClient
	id      string
	self    uint64
	// Wire guild replies have no request IDs. Only one query/change sequence
	// is selected on this module's socket at a time.
	calls      sync.Mutex
	mu         sync.Mutex
	closed     bool
	epoch      [16]byte
	generation uint64
	waiting    *query
	attempts   map[string]*attempt
	active     *attempt
}

func NewService(session modv1.SessionClient, id string, self uint64) *Service {
	s := &Service{session: session, id: id, self: self, attempts: make(map[string]*attempt)}
	rand.Read(s.epoch[:])
	return s
}
func denied(reason string) error { return status.Error(codes.FailedPrecondition, reason) }
func sameVisit(a, b *modv1.TransportScope) bool {
	return a.GetVisitBound() && b.GetVisitBound() && a.ConnectionId != "" && a.ConnectionId == b.ConnectionId &&
		a.SelfGuid != 0 && a.SelfGuid == b.SelfGuid && a.VisitRevision != 0 && a.VisitRevision == b.VisitRevision && a.MapId == b.MapId
}
func (s *Service) actor(a *guildv1.Actor) error {
	if a.GetGuildId() == 0 || a.GetVisitRevision() == 0 || a.GetSessionId() != s.id || a.GetSelfGuid() != s.self {
		return denied("current body, own guild and World visit required")
	}
	return nil
}

func (s *Service) world(ctx context.Context, actor *guildv1.Actor, vault *guildv1.Vault) (*worldv1.SnapshotResponse, *modv1.TransportScope, error) {
	req, _ := anypb.New(&worldv1.SnapshotRequest{GameObjectEntry: vault.GetEntry()})
	reply, err := s.session.InvokeModule(ctx, &modv1.InvokeModuleRequest{Module: "buddy-world", Method: "snapshot", Request: req})
	if err != nil {
		return nil, nil, err
	}
	w := &worldv1.SnapshotResponse{}
	if err = reply.GetResult().UnmarshalTo(w); err != nil {
		return nil, nil, err
	}
	me, authority := w.GetSelf(), w.GetSelfMotionAuthority()
	scope := authority.GetTransportScope()
	if !me.GetPresent() || me.GetGuid() != s.self || !me.GetMapKnown() || w.VisitRevision != actor.VisitRevision ||
		authority.GetSelfGuid() != s.self || authority.GetVisitRevision() != w.VisitRevision || !scope.GetVisitBound() ||
		scope.GetConnectionId() == "" || scope.GetSelfGuid() != s.self || scope.GetVisitRevision() == 0 || scope.GetMapId() != me.MapId {
		return nil, nil, denied("own World and physical visit are unavailable or changed")
	}
	if vault != nil {
		if vault.Entry == 0 || vault.Guid>>48 != 0xf110 || uint32(vault.Guid>>24)&0xffffff != vault.Entry || vault.Guid&0xffffff == 0 || vault.PositionRevision == 0 ||
			!me.GetAliveKnown() || !me.GetAlive() {
			return nil, nil, denied("living body and an exact observed guild vault required")
		}
		found := false
		for _, goState := range w.RequestedGameObjects {
			if goState.GetGuid() != vault.Guid {
				continue
			}
			if found || !goState.Present || !goState.MapKnown || goState.MapId != me.MapId || !goState.PositionKnown || goState.PositionRevision != vault.PositionRevision ||
				goState.Entry != vault.Entry || !goState.TypeKnown || goState.GameObjectType != 34 {
				return nil, nil, denied("guild vault observation changed")
			}
			found = true
		}
		if !found {
			return nil, nil, denied("selected guild vault is no longer present")
		}
	}
	return w, &modv1.TransportScope{ConnectionId: scope.ConnectionId, SelfGuid: s.self, VisitBound: true, VisitRevision: scope.VisitRevision, MapId: scope.MapId}, nil
}

func (s *Service) query(ctx context.Context, request, reply uint32, body []byte, guild uint32, scope *modv1.TransportScope) ([]byte, error) {
	q := &query{opcode: reply, guild: guild, scope: scope, reply: make(chan queryResult, 1)}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, denied("session closing")
	}
	s.waiting = q
	s.mu.Unlock()
	defer func() { s.mu.Lock(); s.waiting = nil; s.mu.Unlock() }()
	if _, err := s.session.SendPacket(ctx, &modv1.SendPacketRequest{Opcode: request, Payload: body, TransportScope: scope}); err != nil {
		return nil, err
	}
	select {
	case r := <-q.reply:
		return r.payload, r.err
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
}

func (s *Service) Inspect(ctx context.Context, q *guildv1.InspectRequest) (*guildv1.Observation, error) {
	s.calls.Lock()
	defer s.calls.Unlock()
	v, _, err := s.observe(ctx, q.GetActor(), q.GetVault())
	return v, err
}

type observedSource struct {
	scope      *modv1.TransportScope
	generation uint64
	digest     [sha256.Size]byte
}

func (s *Service) observe(ctx context.Context, actor *guildv1.Actor, vault *guildv1.Vault) (*guildv1.Observation, *observedSource, error) {
	if err := s.actor(actor); err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	s.mu.Lock()
	generation := s.generation
	s.mu.Unlock()
	_, scope, err := s.world(ctx, actor, vault)
	if err != nil {
		return nil, nil, err
	}
	var reads modcb.GuildSetupReads
	get := func(request, reply uint32, body []byte) ([]byte, error) {
		payload, err := s.query(ctx, request, reply, body, actor.GuildId, scope)
		if err == nil {
			reads.Observe(reply, payload)
		}
		return payload, err
	}
	b, err := get(opcode.CMSGGuildInfo, opcode.SMSGGuildInfo, nil)
	if err != nil {
		return nil, nil, err
	}
	name, err := guildInfo(b)
	if err != nil {
		return nil, nil, err
	}
	b, err = get(opcode.CMSGGuildQuery, opcode.SMSGGuildQueryResponse, binary.LittleEndian.AppendUint32(nil, actor.GuildId))
	if err != nil {
		return nil, nil, err
	}
	guildName, names, err := guildNames(b, actor.GuildId)
	// GuildInfo identifies the body's actual guild; QueryGuildInfo names the
	// requested ID. Realm guild names are unique. Neither read suffices alone.
	if err != nil || name != guildName {
		return nil, nil, denied("selected guild ID and own guild name disagree")
	}
	b, err = get(opcode.CMSGGuildRoster, opcode.SMSGGuildRoster, nil)
	if err != nil {
		return nil, nil, err
	}
	ranks, members, selfRank, err := guildRoster(b, names, s.self)
	if err != nil {
		return nil, nil, err
	}
	b, err = get(opcode.MSGGuildPermissions, opcode.MSGGuildPermissions, nil)
	if err != nil {
		return nil, nil, err
	}
	tabs, err := permissions(b, ranks[selfRank])
	if err != nil {
		return nil, nil, err
	}
	if vault != nil {
		packet := append(binary.LittleEndian.AppendUint64(nil, vault.Guid), 1)
		b, err = get(opcode.CMSGGuildBankerActivate, opcode.SMSGGuildBankList, packet)
		if err != nil {
			return nil, nil, err
		}
		vaultTabs, err := fullBankTabCount(b)
		if err != nil || vaultTabs != tabs {
			return nil, nil, denied("actual full bank list and purchased tab count disagree")
		}
	}
	w, current, err := s.world(ctx, actor, vault)
	if err != nil {
		return nil, nil, err
	}
	s.mu.Lock()
	currentGeneration := s.generation
	closed := s.closed
	s.mu.Unlock()
	if closed || generation != currentGeneration || !sameVisit(scope, current) {
		return nil, nil, denied("a guild update or world transfer superseded the observation")
	}
	view := &guildv1.Observation{Actor: proto.Clone(actor).(*guildv1.Actor), GuildName: name, SelfRank: selfRank, Ranks: ranks, Members: members, PurchasedTabs: tabs}
	if vault != nil {
		view.Vault = proto.Clone(vault).(*guildv1.Vault)
		if w.SelfCopperKnown && w.SelfCopperRevision != 0 {
			view.SelfCopper = proto.Uint32(w.SelfCopper)
			view.CopperRevision = w.SelfCopperRevision
		}
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(view)
	if err != nil {
		return nil, nil, err
	}
	h := sha256.New()
	h.Write(s.epoch[:])
	h.Write(binary.LittleEndian.AppendUint64(nil, generation))
	h.Write([]byte(scope.ConnectionId))
	h.Write(binary.LittleEndian.AppendUint64(nil, scope.VisitRevision))
	h.Write(data)
	view.Revision = hex.EncodeToString(h.Sum(nil))
	digest, complete := reads.Digest(vault != nil)
	if !complete {
		return nil, nil, denied("incomplete guild setup observation")
	}
	return view, &observedSource{scope: current, generation: generation, digest: digest}, nil
}

func (s *Service) OnPacket(_ context.Context, p *modv1.WorldPacket) (*emptypb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.waiting
	deliver := func(result queryResult) {
		if w != nil {
			select {
			case w.reply <- result:
			default:
			}
		}
	}
	if p.GetTransportScope().GetSelfGuid() != s.self {
		return &emptypb.Empty{}, nil
	}
	if modcb.GuildSetupChanged(p.Opcode, p.Payload) {
		s.generation++
		deliver(queryResult{err: denied("guild state or world visit changed")})
		return &emptypb.Empty{}, nil
	}
	switch p.Opcode {
	case opcode.SMSGGuildCommandResult:
		r := reader{data: p.Payload}
		command := r.word()
		r.text(128)
		code := r.word()
		if r.done() == nil && code != 0 {
			if w != nil && sameVisit(w.scope, p.TransportScope) && (command == 5 && w.opcode == opcode.SMSGGuildRoster || command == 21 && w.opcode == opcode.SMSGGuildBankList) {
				deliver(queryResult{err: denied(fmt.Sprintf("realm guild command %d returned %d", command, code))})
			}
			if a := s.active; a != nil && a.entered && a.op.GetDepositAccess() != nil && sameVisit(a.scope, p.TransportScope) && command == 16 {
				a.op.ObservedCommandError = proto.Uint32(code)
			}
		}
	default:
		if w != nil && p.Opcode == w.opcode && sameVisit(w.scope, p.TransportScope) {
			if p.Opcode != opcode.SMSGGuildQueryResponse || len(p.Payload) >= 4 && binary.LittleEndian.Uint32(p.Payload) == w.guild {
				deliver(queryResult{payload: slices.Clone(p.Payload)})
			}
		}
	}
	return &emptypb.Empty{}, nil
}

func (s *Service) BeforeLogout(context.Context, *emptypb.Empty) (*emptypb.Empty, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.generation++
	if s.waiting != nil {
		select {
		case s.waiting.reply <- queryResult{err: denied("session closing")}:
		default:
		}
	}
	return &emptypb.Empty{}, nil
}
