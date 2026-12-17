package buddymail

// Tests for the general mail-take capability: the full listed-mail exposure,
// TakeMoney (confirmed / rejected / unconfirmed, no replay after an uncertain
// write, COD refusal) and a general TakeItem confirmation. The legacy stipend
// and bag tests are untouched and must keep passing.

import (
	"context"
	"encoding/binary"
	"math"
	"testing"
	"time"

	mailv1 "github.com/agent-wow/agent-wow/modules/buddy-mail/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// buildMailRow encodes one mail row exactly as decodeMailList expects: a 7-byte
// header (size, mail id, type id), the sender (uint64 for type 0, uint32 for
// types 2..5), a 28-byte money/cod/stationery/expiry block, NUL-terminated
// subject and body, an item count, then 118-byte attachment records.
func buildMailRow(mailID uint32, typeID byte, sender uint64, money, cod, stationery uint32, expiry float32, subject string, items []mailAttachment) []byte {
	row := make([]byte, 7)
	binary.LittleEndian.PutUint32(row[2:], mailID)
	row[6] = typeID
	switch typeID {
	case 0:
		s := make([]byte, 8)
		binary.LittleEndian.PutUint64(s, sender)
		row = append(row, s...)
	case 2, 3, 4, 5:
		s := make([]byte, 4)
		binary.LittleEndian.PutUint32(s, uint32(sender))
		row = append(row, s...)
	default:
		panic("bad type id")
	}
	blk := make([]byte, 28)
	binary.LittleEndian.PutUint32(blk[0:], cod)
	binary.LittleEndian.PutUint32(blk[8:], stationery)
	binary.LittleEndian.PutUint32(blk[12:], money)
	binary.LittleEndian.PutUint32(blk[20:], math.Float32bits(expiry))
	row = append(row, blk...)
	row = append(row, []byte(subject)...)
	row = append(row, 0)
	row = append(row, 0)
	row = append(row, byte(len(items)))
	for n, a := range items {
		rec := make([]byte, 118)
		rec[0] = byte(n)
		binary.LittleEndian.PutUint32(rec[1:], a.itemLow)
		binary.LittleEndian.PutUint32(rec[5:], a.entry)
		binary.LittleEndian.PutUint32(rec[101:], a.count)
		row = append(row, rec...)
	}
	binary.LittleEndian.PutUint16(row, uint16(len(row)))
	return row
}

func buildMailList(rows ...[]byte) []byte {
	p := make([]byte, 5)
	binary.LittleEndian.PutUint32(p, uint32(len(rows)))
	p[4] = byte(len(rows))
	for _, r := range rows {
		p = append(p, r...)
	}
	return p
}

// listedMail re-lists (resetting the throttle) and returns the listed mail plus
// the state snapshot carrying the fresh list revision.
func listedMail(t *testing.T, s *Service, mailID uint32) (*mailv1.ListedMail, *mailv1.State) {
	t.Helper()
	s.mu.Lock()
	s.nextList = time.Time{}
	s.mu.Unlock()
	v, err := s.List(context.Background(), &mailv1.ListRequest{})
	if err != nil || !v.ListKnown {
		t.Fatalf("list=%+v err=%v", v, err)
	}
	for _, m := range v.Mails {
		if m.MailId == mailID {
			return m, v
		}
	}
	t.Fatalf("mail %d not in listed mails", mailID)
	return nil, nil
}

func takeMoneyRequest(v *mailv1.State, reqID string, mailID, expected uint32) *mailv1.TakeMoneyRequest {
	return &mailv1.TakeMoneyRequest{SessionId: v.SessionId, RequestId: reqID, ListRevision: v.ListRevision, MailboxGuid: v.MailboxGuid, MailId: mailID, ExpectedCopper: expected}
}

func TestMailListPlayerAndConsoleExposeMoneyAndItems(t *testing.T) {
	player := buildMailRow(88, 0, 4242, 5000, 0, 0, 3.5, "Gear from a friend", []mailAttachment{{index: 0, itemLow: 5001, entry: 2320, count: 2}})
	console := buildMailRow(77, 0, 0, 10000, 0, 61, 0, "Console reward", []mailAttachment{{index: 0, itemLow: 6001, entry: 41599, count: 1}})
	list := buildMailList(player, console)

	entries, err := decodeMailList(list)
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries=%d err=%v", len(entries), err)
	}
	p, c := entries[0], entries[1]
	if p.id != 88 || p.typeID != 0 || p.sender != 4242 || p.money != 5000 || p.cod != 0 || p.stationery != 0 || p.subject != "Gear from a friend" || p.expiry != 3.5 || len(p.attachments) != 1 || p.attachments[0].itemLow != 5001 || p.attachments[0].entry != 2320 || p.attachments[0].count != 2 {
		t.Fatalf("player mail: %+v", p)
	}
	if c.id != 77 || c.sender != 0 || c.money != 10000 || c.stationery != 61 || c.subject != "Console reward" || len(c.attachments) != 1 || c.attachments[0].itemLow != 6001 {
		t.Fatalf("console mail: %+v", c)
	}

	s, f := rig(t)
	f.list = list
	m0, v := listedMail(t, s, 88)
	if m0 == nil || v.ListedMailCount != 2 || len(v.Mails) != 2 {
		t.Fatalf("count=%d mails=%d", v.ListedMailCount, len(v.Mails))
	}
	lm := v.Mails[0]
	if lm.MailId != 88 || lm.SenderType != 0 || lm.SenderGuid != 4242 || lm.Subject != "Gear from a friend" || lm.Money != 5000 || lm.Cod != 0 || lm.Stationery != 0 || lm.Expiry != 3.5 || len(lm.Attachments) != 1 || lm.Attachments[0].AttachmentIndex != 0 || lm.Attachments[0].ItemGuidLow != 5001 || lm.Attachments[0].Entry != 2320 || lm.Attachments[0].Count != 2 {
		t.Fatalf("listed player mail: %+v", lm)
	}
	lc := v.Mails[1]
	if lc.MailId != 77 || lc.SenderGuid != 0 || lc.Money != 10000 || lc.Stationery != 61 || lc.Subject != "Console reward" {
		t.Fatalf("listed console mail: %+v", lc)
	}
	// Neither synthesized mail is a stipend or Party-bags envelope.
	if len(v.Stipends) != 0 || len(v.BagMails) != 0 {
		t.Fatalf("unexpected filtered views: stipends=%v bags=%v", v.Stipends, v.BagMails)
	}
}

func TestTakeMoneyConfirmedRejectedUnconfirmed(t *testing.T) {
	for _, test := range []struct {
		name     string
		ack      bool
		delta    uint32
		ackError uint32
		want     mailv1.ClaimStatus
	}{
		{"both", true, 10000, 0, mailv1.ClaimStatus_CLAIM_CONFIRMED},
		{"ack_only", true, 0, 0, mailv1.ClaimStatus_CLAIM_UNCONFIRMED},
		{"wallet_only", false, 10000, 0, mailv1.ClaimStatus_CLAIM_UNCONFIRMED},
		{"partial_money", true, 9999, 0, mailv1.ClaimStatus_CLAIM_UNCONFIRMED},
		{"server_rejected", true, 0, 6, mailv1.ClaimStatus_CLAIM_SERVER_REJECTED},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, f := rig(t)
			f.ack, f.walletDelta, f.ackError = test.ack, test.delta, test.ackError
			m, v := listedMail(t, s, 77)
			req := takeMoneyRequest(v, "take-1", m.MailId, m.Money)
			st, err := s.TakeMoney(context.Background(), req)
			if err != nil || st.LastTakeMoney == nil || st.LastTakeMoney.Status != test.want {
				t.Fatalf("st=%+v err=%v", st, err)
			}
			confirmed := test.want == mailv1.ClaimStatus_CLAIM_CONFIRMED
			if (st.LastTakeMoney.ConfirmedCopper == m.Money) != confirmed {
				t.Fatal("optimistic confirm")
			}
			if st.LastTakeMoney.ExpectedCopper != m.Money || st.LastTakeMoney.BaselineCopper != 500 {
				t.Fatalf("baseline: %+v", st.LastTakeMoney)
			}
			if f.releases != 2 {
				t.Fatal("lease leaked")
			}
		})
	}
}

func TestTakeMoneyNoReplayAfterUnknown(t *testing.T) {
	s, f := rig(t)
	f.ack, f.walletDelta = false, 0
	m, v := listedMail(t, s, 77)
	req := takeMoneyRequest(v, "r1", m.MailId, m.Money)
	st, err := s.TakeMoney(context.Background(), req)
	if err != nil || st.LastTakeMoney.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	// The same request id is idempotent: it returns the receipt, never rewrites.
	st2, err := s.TakeMoney(context.Background(), req)
	if err != nil || st2.LastTakeMoney.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
		t.Fatalf("idempotent replay: %+v %v", st2, err)
	}
	if len(f.sends) != 2 {
		t.Fatalf("replayed write: sends=%d", len(f.sends))
	}
	// A different mail is independent and not blocked by this mail's unknown.
	f.list = buildMailList(
		buildMailRow(77, 0, 0, 10000, 0, 61, 0, "Training stipend", nil),
		buildMailRow(91, 0, 0, 2500, 0, 0, 0, "Other", nil),
	)
	mo, vo := listedMail(t, s, 91)
	reqOther := takeMoneyRequest(vo, "r-other", mo.MailId, mo.Money)
	if _, err := s.TakeMoney(context.Background(), reqOther); err != nil {
		t.Fatalf("independent mail blocked: %v", err)
	}
}

// TestTakeMoneyTwoRequestsSameMailDistinctReceipts is the regression test for the
// AGENTS.md 6 Dec rule: Go must not refuse, drop or postpone a new Lua press because
// an earlier press is pending or UNKNOWN. Two takes of the same mail with different
// request ids: the first is left unconfirmed, the second is still written and gets its
// own receipt, and both receipts stay distinct. The second receipt reports the first
// via PriorUnresolved so Lua never has to guess which press a server result belongs to.
func TestTakeMoneyTwoRequestsSameMailDistinctReceipts(t *testing.T) {
	s, f := rig(t)
	f.ack, f.walletDelta = false, 0
	m, v := listedMail(t, s, 77)
	req1 := takeMoneyRequest(v, "first", m.MailId, m.Money)
	st1, err := s.TakeMoney(context.Background(), req1)
	if err != nil || st1.LastTakeMoney.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
		t.Fatalf("first take: st=%+v err=%v", st1, err)
	}
	// The second take carries a new request id for the same mail. It must be admitted
	// and written even though the first is still unconfirmed.
	req2 := takeMoneyRequest(v, "second", m.MailId, m.Money)
	st2, err := s.TakeMoney(context.Background(), req2)
	if err != nil {
		t.Fatalf("second take refused past an unconfirmed first: %v", err)
	}
	if st2.LastTakeMoney == nil || st2.LastTakeMoney.RequestId != "second" {
		t.Fatalf("second take did not get its own receipt: %+v", st2.LastTakeMoney)
	}
	if !st2.LastTakeMoney.TransportWritten {
		t.Fatalf("second take was not written: %+v", st2.LastTakeMoney)
	}
	if len(st2.LastTakeMoney.PriorUnresolved) != 1 || st2.LastTakeMoney.PriorUnresolved[0] != "first" {
		t.Fatalf("second receipt did not report the prior unresolved: %+v", st2.LastTakeMoney.PriorUnresolved)
	}
	// Both receipts stay distinct: the first is untouched and still unconfirmed.
	var first, second *mailv1.TakeMoneyReceipt
	for _, r := range st2.TakeMoneyReceipts {
		switch r.RequestId {
		case "first":
			first = r
		case "second":
			second = r
		}
	}
	if first == nil || first.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || first.Reconciled {
		t.Fatalf("first receipt lost or altered: %+v", first)
	}
	if second == nil || second.RequestId != "second" || second.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED {
		t.Fatalf("second receipt missing or altered: %+v", second)
	}
}

func TestTakeMoneyReconciledByFreshListAllowsNewTake(t *testing.T) {
	s, f := rig(t)
	f.ack, f.walletDelta = false, 0
	m, v := listedMail(t, s, 77)
	req := takeMoneyRequest(v, "r1", m.MailId, m.Money)
	st, err := s.TakeMoney(context.Background(), req)
	if err != nil || st.LastTakeMoney.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || st.LastTakeMoney.Reconciled {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	// A newer list reports the money, but cannot identify which request it followed.
	_, v2 := listedMail(t, s, 77)
	if v2.ListRevision == v.ListRevision {
		t.Fatal("list did not advance")
	}
	st, err = s.GetState(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	var found *mailv1.TakeMoneyReceipt
	for _, r := range st.TakeMoneyReceipts {
		if r.RequestId == "r1" {
			found = r
		}
	}
	if found == nil || !found.Reconciled || found.Reason != "reconciled_mail_still_listed" {
		t.Fatalf("not reconciled: %+v", found)
	}
	// A second press is independent. The single ACK could still be for r1.
	f.ack, f.walletDelta = true, 10000
	req3 := takeMoneyRequest(v2, "r3", m.MailId, m.Money)
	st3, err := s.TakeMoney(context.Background(), req3)
	if err != nil || len(f.sends) != 4 || len(st3.TakeMoneyReceipts) != 2 || !st3.LastTakeMoney.TransportWritten || st3.LastTakeMoney.RequestId != "r3" {
		t.Fatal("second transport missing", st3, err)
	}
	if p := st3.LastTakeMoney.PriorUnresolved; len(p) != 1 || p[0] != "r1" {
		t.Error("relist lost r1", p)
	}
	for _, r := range st3.TakeMoneyReceipts {
		if r.Status != mailv1.ClaimStatus_CLAIM_UNCONFIRMED || r.ServerAcknowledged || r.ConfirmedCopper != 0 {
			t.Errorf("assigned an ambiguous reply after relist: %v", r)
		}
	}
}

func TestTakeMoneyRefusesCOD(t *testing.T) {
	s, f := rig(t)
	f.list = buildMailList(buildMailRow(99, 0, 0, 5000, 500, 0, 0, "COD package", nil))
	m, v := listedMail(t, s, 99)
	if m.Cod != 500 {
		t.Fatalf("cod not exposed: %+v", m)
	}
	req := takeMoneyRequest(v, "cod-1", m.MailId, m.Money)
	if _, err := s.TakeMoney(context.Background(), req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("COD accepted: %v", err)
	}
	if len(f.sends) != 1 {
		t.Fatalf("COD wrote a take: sends=%d", len(f.sends))
	}
}

func TestTakeMoneyMismatchedExpectedCopperRefused(t *testing.T) {
	s, f := rig(t)
	m, v := listedMail(t, s, 77)
	req := takeMoneyRequest(v, "mismatch", m.MailId, m.Money+1)
	if _, err := s.TakeMoney(context.Background(), req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("mismatched expected accepted: %v", err)
	}
	if len(f.sends) != 1 {
		t.Fatalf("mismatched expected wrote: sends=%d", len(f.sends))
	}
}

func TestTakeItemConfirmedGeneralAttachment(t *testing.T) {
	s, f := bagRig(t)
	s.mu.Lock()
	s.nextList = time.Time{}
	s.mu.Unlock()
	v, err := s.List(context.Background(), &mailv1.ListRequest{})
	if err != nil || !v.ListKnown || len(v.Mails) == 0 {
		t.Fatalf("list=%+v err=%v", v, err)
	}
	m := v.Mails[0]
	if len(m.Attachments) == 0 {
		t.Fatal("no attachments")
	}
	a := m.Attachments[0]
	req := &mailv1.TakeItemRequest{SessionId: v.SessionId, RequestId: "item-1", ListRevision: v.ListRevision, MailboxGuid: v.MailboxGuid, MailId: m.MailId, AttachmentIndex: a.AttachmentIndex, ItemGuidLow: a.ItemGuidLow, ExpectedCount: a.Count, ExpectedInventoryRevision: f.w.InventoryRevision}
	st, err := s.TakeItem(context.Background(), req)
	if err != nil || st.LastTakeItem == nil || st.LastTakeItem.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED {
		t.Fatalf("st=%+v err=%v", st, err)
	}
	if !st.LastTakeItem.ServerAcknowledged || !st.LastTakeItem.InventoryConfirmed {
		t.Fatalf("missing proof: %+v", st.LastTakeItem)
	}
	// Idempotent replay of the same request id returns the receipt without a rewrite.
	st2, err := s.TakeItem(context.Background(), req)
	if err != nil || st2.LastTakeItem.Status != mailv1.ClaimStatus_CLAIM_CONFIRMED {
		t.Fatalf("idempotent: %+v %v", st2, err)
	}
	takes := 0
	for _, sent := range f.sends {
		if sent.Opcode == opcode.CMSGMailTakeItem {
			takes++
		}
	}
	if takes != 1 {
		t.Fatalf("item take wrote %d times", takes)
	}
}

func TestTakeItemRefusesCOD(t *testing.T) {
	s, f := bagRig(t)
	f.list = buildMailList(buildMailRow(99, 0, 0, 0, 500, 0, 0, "COD package", []mailAttachment{{index: 0, itemLow: 7001, entry: 2320, count: 1}}))
	s.mu.Lock()
	s.nextList = time.Time{}
	s.mu.Unlock()
	v, err := s.List(context.Background(), &mailv1.ListRequest{})
	if err != nil || !v.ListKnown {
		t.Fatalf("list=%+v err=%v", v, err)
	}
	req := &mailv1.TakeItemRequest{SessionId: v.SessionId, RequestId: "cod-item", ListRevision: v.ListRevision, MailboxGuid: v.MailboxGuid, MailId: 99, AttachmentIndex: 0, ItemGuidLow: 7001, ExpectedCount: 1, ExpectedInventoryRevision: f.w.InventoryRevision}
	if _, err := s.TakeItem(context.Background(), req); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("COD item accepted: %v", err)
	}
	for _, sent := range f.sends {
		if sent.Opcode == opcode.CMSGMailTakeItem {
			t.Fatal("COD item wrote")
		}
	}
}
