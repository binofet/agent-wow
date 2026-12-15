package buddyparty

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
)

// Fixed public wire fixtures: Joel (GUID 3) starts; Arlen (GUID 2) is self.
const (
	readyStartJoelHex     = "0300000000000000"
	readyStartSelfHex     = "0200000000000000"
	readyConfirmJoelYes   = "030000000000000001"
	readyConfirmArlenNo   = "020000000000000000"
	readyConfirmStranger  = "090000000000000001"
	readyConfirmWeirdByte = "030000000000000007"
)

func readyService(t *testing.T) (*Service, *packetRecorder, *time.Time) {
	t.Helper()
	recorder := &packetRecorder{}
	s := NewService(recorder, "body-one", 2, "Arlen")
	now := time.UnixMilli(1_000_000)
	s.now = func() time.Time { return now }
	return s, recorder, &now
}

func member(check *partyv1.ReadyCheck, guid uint64) *partyv1.ReadyCheckMember {
	for _, m := range check.GetMembers() {
		if m.Guid == guid {
			return m
		}
	}
	return nil
}

func TestReadyCheckStartedByOtherMemberAnswersAndFinish(t *testing.T) {
	s, recorder, now := readyService(t)
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmJoelYes))
	deliver(t, s, opcode.MSGRaidReadyCheckFinished, nil)
	if got := state(t, s); got.ReadyCheck != nil || got.IgnoredPackets != 2 {
		t.Fatal("answer or finish without an observed start was recorded", got)
	}
	deliver(t, s, opcode.SMSGGroupList, unhex(t, duoHex))
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, readyStartJoelHex))
	*now = now.Add(2500 * time.Millisecond)
	check := state(t, s).ReadyCheck
	if check == nil || check.Sequence != 1 || !check.Active || check.Finished || check.InitiatorGuid != 3 || check.InitiatedBySelf ||
		check.StartedUnixMs != 1_000_000 || check.AgeMs != 2500 || len(check.Members) != 2 || check.OwnAnswerSent {
		t.Fatal("started check mismatch", check)
	}
	for _, guid := range []uint64{2, 3} {
		if m := member(check, guid); m == nil || m.Reported || m.Answer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_UNKNOWN {
			t.Fatal("roster member not seeded as unknown", guid, check)
		}
	}
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmJoelYes))
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmArlenNo))
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmStranger))
	check = state(t, s).ReadyCheck
	if m := member(check, 3); m == nil || !m.Reported || m.Answer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_READY || m.WireState != 1 {
		t.Fatal("ready answer not recorded", check)
	}
	if m := member(check, 2); m == nil || m.Answer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_NOT_READY {
		t.Fatal("not-ready answer not recorded", check)
	}
	if m := member(check, 9); m == nil || m.Answer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_READY || len(check.Members) != 3 {
		t.Fatal("server-reported answer of an unrostered GUID lost", check)
	}
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmWeirdByte))
	if m := member(state(t, s).ReadyCheck, 3); m.Answer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_UNKNOWN || m.WireState != 7 || !m.Reported {
		t.Fatal("unknown wire state was guessed", m)
	}
	deliver(t, s, opcode.MSGRaidReadyCheckFinished, nil)
	check = state(t, s).ReadyCheck
	if check.Active || !check.Finished || check.FinishedRevision == 0 || check.FinishedUnixMs != 1_002_500 || len(recorder.snapshot()) != 0 {
		t.Fatal("finish mismatch or automatic press", check)
	}
	raw, err := protojson.Marshal(check)
	if err != nil || !bytes.Contains(raw, []byte(`"initiatorGuid"`)) || !bytes.Contains(raw, []byte(`"finished":true`)) {
		t.Fatal("public JSON field names changed", string(raw), err)
	}
}

func TestReadyCheckStartedBySelfAndNewCheckResets(t *testing.T) {
	s, _, _ := readyService(t)
	deliver(t, s, opcode.SMSGGroupList, unhex(t, duoHex))
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, readyStartSelfHex))
	deliver(t, s, opcode.MSGRaidReadyCheckConfirm, unhex(t, readyConfirmJoelYes))
	if _, err := s.AnswerReadyCheck(context.Background(), &partyv1.AnswerReadyCheckRequest{SessionId: "body-one", RequestId: "a1", Ready: true}); err != nil {
		t.Fatal(err)
	}
	first := state(t, s).ReadyCheck
	if first.Sequence != 1 || !first.InitiatedBySelf || first.InitiatorGuid != 2 || !first.OwnAnswerSent ||
		first.OwnAnswer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_READY || first.OwnAnswerRequestId != "a1" {
		t.Fatal("self-started check mismatch", first)
	}
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, readyStartJoelHex))
	second := state(t, s).ReadyCheck
	if second.Sequence != 2 || !second.Active || second.InitiatedBySelf || second.OwnAnswerSent || second.OwnAnswerRequestId != "" ||
		second.OwnAnswer != partyv1.ReadyCheckAnswerState_READY_CHECK_ANSWER_UNKNOWN || len(second.Members) != 2 || member(second, 3).Reported {
		t.Fatal("new check did not reset previous answers", second)
	}
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, "0300000000000000ff"))
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, "0000000000000000"))
	deliver(t, s, opcode.MSGRaidReadyCheckFinished, []byte{0})
	if got := state(t, s); got.MalformedPackets != 3 || got.ReadyCheck.Sequence != 2 || !got.ReadyCheck.Active {
		t.Fatal("malformed ready-check packets changed state", got)
	}
	deliver(t, s, opcode.SMSGGroupDestroyed, nil)
	if got := state(t, s).ReadyCheck; got.Active || got.Finished || !got.EndedWithoutFinish {
		t.Fatal("leaving the group left the check active", got)
	}
}

func TestReadyCheckPressesWriteExactPackets(t *testing.T) {
	s, recorder, _ := readyService(t)
	ctx := context.Background()
	for _, bad := range []*partyv1.StartReadyCheckRequest{nil, {}, {SessionId: "body-one"}, {RequestId: "r"}} {
		if _, err := s.StartReadyCheck(ctx, bad); status.Code(err) != codes.InvalidArgument {
			t.Fatal("unbound start accepted", bad, err)
		}
	}
	if _, err := s.StartReadyCheck(ctx, &partyv1.StartReadyCheckRequest{SessionId: "old-body", RequestId: "r"}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("start for a replaced session accepted", err)
	}
	// No group or leadership pre-veto: the server decides.
	started, err := s.StartReadyCheck(ctx, &partyv1.StartReadyCheckRequest{SessionId: "body-one", RequestId: "start-1"})
	packets := recorder.snapshot()
	if err != nil || !started.TransportWritten || started.RequestId != "start-1" || started.PriorCheckSequence != 0 || len(packets) != 1 ||
		packets[0].Opcode != uint32(opcode.MSGRaidReadyCheck) || len(packets[0].Payload) != 0 {
		t.Fatalf("start packet mismatch: %v %v %v", started, err, packets)
	}
	if state(t, s).ReadyCheck != nil {
		t.Fatal("transport write fabricated a started check")
	}
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, readyStartJoelHex))
	for i, ready := range []bool{true, false, true} {
		got, err := s.AnswerReadyCheck(ctx, &partyv1.AnswerReadyCheckRequest{SessionId: "body-one", RequestId: "ans", Ready: ready, CheckSequence: 1})
		packets = recorder.snapshot()
		want := []byte{0}
		if ready {
			want = []byte{1}
		}
		if err != nil || !got.TransportWritten || got.CheckSequence != 1 || got.Ready != ready || len(packets) != i+2 ||
			packets[i+1].Opcode != uint32(opcode.MSGRaidReadyCheck) || !bytes.Equal(packets[i+1].Payload, want) {
			t.Fatalf("answer packet mismatch: %v %v %v", got, err, packets)
		}
	}
	if _, err := s.AnswerReadyCheck(ctx, &partyv1.AnswerReadyCheckRequest{SessionId: "body-one", RequestId: "stale", Ready: true, CheckSequence: 7}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("answer bound to another check accepted", err)
	}
	recorder.write = func(context.Context) error { return errors.New("ambiguous transport") }
	if _, err := s.AnswerReadyCheck(ctx, &partyv1.AnswerReadyCheckRequest{SessionId: "body-one", RequestId: "lost", Ready: false}); err == nil {
		t.Fatal("transport failure reported as written")
	}
	if check := state(t, s).ReadyCheck; check.OwnAnswerSent || check.OwnAnswerRequestId != "lost" {
		t.Fatal("failed answer recorded as sent", check)
	}
}

func TestAnswerReadyCheckWithoutActiveCheckWritesNothing(t *testing.T) {
	s, recorder, _ := readyService(t)
	ctx := context.Background()
	request := &partyv1.AnswerReadyCheckRequest{SessionId: "body-one", RequestId: "a", Ready: true}
	if _, err := s.AnswerReadyCheck(ctx, request); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("answer with no observed check", err)
	}
	deliver(t, s, opcode.MSGRaidReadyCheck, unhex(t, readyStartJoelHex))
	deliver(t, s, opcode.MSGRaidReadyCheckFinished, nil)
	if _, err := s.AnswerReadyCheck(ctx, request); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("answer to a finished check", err)
	}
	if packets := recorder.snapshot(); len(packets) != 0 {
		t.Fatal("refused answer wrote a packet", packets)
	}
}
