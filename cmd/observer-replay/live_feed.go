package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The event feed renders the watched companion's social and loot events in
// the viewer's ordinary chat frame. It reads public observations only:
// buddy-chat.poll for chat and system lines, buddy-inventory.loot_events for
// group rolls, receipts and money, and the older rolls/roll_results and
// buddy-loot.state observations on clients that predate loot_events. It never
// writes to the companion and never answers a roll on its behalf.

const eventFeedInterval = 500 * time.Millisecond

// The viewer is still loading the world when the feed attaches; one plain
// line after it settles shows the feed is reaching the chat frame.
var eventFeedGreeting = 15 * time.Second

const (
	chatSystem        = 0
	chatParty         = 2
	chatWhisper       = 7
	chatWhisperInform = 9
	chatPartyLeader   = 51
)

const (
	feedColorSystem  = "ffffff00"
	feedColorParty   = "ffaaaaff"
	feedColorLeader  = "ff76c8ff"
	feedColorWhisper = "ffff80ff"
	feedColorLoot    = "ff00aa00"
	feedColorRoll    = "ffffd100"
	feedColorMoney   = "ffffff00"
)

var itemQualityColors = [...]string{"ff9d9d9d", "ffffffff", "ff1eff00", "ff0070dd", "ffa335ee", "ffff8000", "ffe6cc80", "ffe6cc80"}

type feedChatMessage struct {
	Sequence     uint64 `json:",string"`
	Channel      any
	SenderGUID   uint64 `json:"senderGuid,string"`
	ReceiverGUID uint64 `json:"receiverGuid,string"`
	Text         string
	Self         bool
}

type feedChatBatch struct {
	Messages       []feedChatMessage
	NextSequence   uint64 `json:",string"`
	LatestSequence uint64 `json:",string"`
	SessionID      string `json:"sessionId"`
}

type feedLootEvent struct {
	Sequence     uint64 `json:",string"`
	Kind         string
	RollGUID     uint64 `json:"rollGuid,string"`
	ItemEntry    uint32
	ItemCount    uint32
	PlayerGUID   uint64 `json:"playerGuid,string"`
	RollNumber   uint32
	Choice       string
	AutoPass     bool
	CountdownMs  uint32
	OfferedMask  uint32
	MoneyCopper  uint32
	MoneyShared  bool
	ItemCreated  bool
	ItemName     string
	ItemQuality  uint32
	ItemTemplate bool `json:"itemTemplateKnown"`
}

type feedLootBatch struct {
	SessionID      string `json:"sessionId"`
	Events         []feedLootEvent
	NextSequence   uint64 `json:",string"`
	LatestSequence uint64 `json:",string"`
	CursorLost     bool
}

// Older clients without loot_events.
type feedRollState struct {
	SessionID string `json:"sessionId"`
	Offers    []struct {
		RollGUID    uint64 `json:"rollGuid,string"`
		Revision    uint64 `json:",string"`
		ItemEntry   uint32
		ItemCount   uint32
		RemainingMs uint64 `json:",string"`
		OfferedMask uint32
	}
	Receipts []struct {
		RequestID          string `json:"requestId"`
		RollGUID           uint64 `json:"rollGuid,string"`
		Choice             string
		ServerVoteObserved bool
	}
	Metadata []struct {
		ItemID  uint32 `json:"itemId"`
		Name    string
		Quality uint32
	}
}

type feedRollResults struct {
	SessionID string `json:"sessionId"`
	Results   []struct {
		RollGUID      uint64 `json:"rollGuid,string"`
		ItemEntry     uint32
		WinnerGUID    uint64 `json:"winnerGuid,string"`
		RollNumber    uint32
		WinningChoice string
		AllPassed     bool
	}
}

type feedLootState struct {
	SessionID            string `json:"sessionId"`
	MoneyAwardedNotified uint64 `json:",string"`
	RecentItems          []struct {
		ItemID uint32 `json:"itemId"`
		Count  uint32
	}
}

type eventFeed struct {
	b         *liveBuddy
	world     *worldWire
	skipParty bool

	chatSession string
	chatAfter   uint64
	chatReady   bool

	lootMode    int // 0 unknown, 1 loot_events, 2 legacy observations
	lootSession string
	lootAfter   uint64
	lootReady   bool

	legacyOffers  map[uint64]bool
	legacyEntries map[uint64]uint32
	legacyVotes   map[string]bool
	legacyResults map[uint64]bool
	legacyMoney   uint64
	legacyItems   []string
	legacyReady   bool
	itemNames     map[uint32]feedItem

	names     map[uint64]string
	namesRead time.Time
}

type feedItem struct {
	name    string
	quality uint32
}

func (b *liveBuddy) sendEventFeed(ctx context.Context, world *worldWire, skipParty bool) error {
	feed := &eventFeed{b: b, world: world, skipParty: skipParty, itemNames: map[uint32]feedItem{}}
	log.Printf("Event feed attached to %s", b.character.Name)
	tick := time.NewTicker(eventFeedInterval)
	defer tick.Stop()
	greetAt := time.Now().Add(eventFeedGreeting)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		var lines []string
		if !greetAt.IsZero() && time.Now().After(greetAt) {
			greetAt = time.Time{}
			lines = append(lines, "Event feed: party chat, loot rolls and loot for "+b.character.Name+" appear here.")
		}
		lines = append(lines, feed.pollChat(ctx)...)
		lines = append(lines, feed.pollLoot(ctx)...)
		for _, line := range lines {
			log.Printf("Event feed line: %q", line)
			if err := world.write(opcode.SMSGMessagechat, systemChat(line)); err != nil {
				return err
			}
		}
	}
}

// systemChat builds an ordinary CHAT_MSG_SYSTEM body in the layout of
// ChatHandler::BuildChatPacket: type, language, sender, flags, receiver,
// text length including NUL, text and chat tag.
func systemChat(text string) []byte {
	if len(text) > 1000 {
		text = text[:1000]
	}
	body := []byte{chatSystem, 0, 0, 0, 0}
	body = binary.LittleEndian.AppendUint64(body, 0)
	body = binary.LittleEndian.AppendUint32(body, 0)
	body = binary.LittleEndian.AppendUint64(body, 0)
	body = binary.LittleEndian.AppendUint32(body, uint32(len(text)+1))
	body = append(append(body, text...), 0)
	return append(body, 0)
}

func colored(color, text string) string { return "|c" + color + text + "|r" }

// Escape a free-text chat line so it cannot form UI escape sequences in the
// viewer. Item links from the realm stay as they were sent.
func plainChat(text string) string {
	text = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	return text
}

func (f *eventFeed) refreshNames(ctx context.Context) {
	if time.Since(f.namesRead) < 5*time.Second && f.names != nil {
		return
	}
	f.namesRead = time.Now()
	names := map[uint64]string{f.b.character.GUID: f.b.character.Name}
	party := f.b.readPartyNames(ctx)
	if party.SessionID == f.b.session && party.Group.Known {
		for _, member := range party.Group.Members {
			if validCharacterName(member.Name) {
				names[member.GUID] = member.Name
			}
		}
	}
	f.world.namesMu.RLock()
	for guid, c := range f.world.liveNames {
		if _, ok := names[guid]; !ok && validCharacterName(c.Name) {
			names[guid] = c.Name
		}
	}
	f.world.namesMu.RUnlock()
	f.names = names
}

func (f *eventFeed) name(guid uint64) string {
	if name, ok := f.names[guid]; ok {
		return name
	}
	return "Player " + strconv.FormatUint(guid, 10)
}

func (f *eventFeed) player(guid uint64) string {
	name := f.name(guid)
	if guid == f.b.character.GUID {
		return name
	}
	return "|Hplayer:" + name + "|h[" + name + "]|h"
}

func chatChannel(raw any) int {
	switch v := raw.(type) {
	case nil:
		return chatSystem
	case float64:
		return int(v)
	case string:
		switch v {
		case "CHANNEL_UNSPECIFIED":
			return chatSystem
		case "SAY":
			return 1
		case "PARTY":
			return chatParty
		case "WHISPER":
			return chatWhisper
		case "WHISPER_INFORM":
			return chatWhisperInform
		case "PARTY_LEADER":
			return chatPartyLeader
		}
	}
	return -1
}

func (f *eventFeed) pollChat(ctx context.Context) []string {
	var batch feedChatBatch
	params := map[string]any{"afterSequence": strconv.FormatUint(f.chatAfter, 10), "limit": 256}
	if f.chatSession != "" {
		params["sessionId"] = f.chatSession
	}
	if err := f.b.readWithParams(ctx, "buddy-chat.poll", params, &batch); err != nil {
		var rpcError *liveRPCError
		if errors.As(err, &rpcError) {
			f.chatSession, f.chatAfter, f.chatReady = "", 0, false
		}
		return nil
	}
	if !f.chatReady {
		// Start at the tail. The viewer shows what happens while it watches.
		f.chatSession, f.chatAfter, f.chatReady = batch.SessionID, batch.LatestSequence, true
		return nil
	}
	f.chatAfter = batch.NextSequence
	if len(batch.Messages) == 0 {
		return nil
	}
	f.refreshNames(ctx)
	var lines []string
	for _, m := range batch.Messages {
		text := plainChat(m.Text)
		switch chatChannel(m.Channel) {
		case chatSystem:
			lines = append(lines, colored(feedColorSystem, text))
		case chatParty, chatPartyLeader:
			if f.skipParty {
				continue // the scoped party sideband shows these natively
			}
			label, color := "Party", feedColorParty
			if chatChannel(m.Channel) == chatPartyLeader {
				label, color = "Party Leader", feedColorLeader
			}
			lines = append(lines, colored(color, "["+label+"] "+f.player(m.SenderGUID)+": "+text))
		case chatWhisper:
			lines = append(lines, colored(feedColorWhisper, f.player(m.SenderGUID)+" whispers "+f.b.character.Name+": "+text))
		case chatWhisperInform:
			lines = append(lines, colored(feedColorWhisper, f.b.character.Name+" whispers "+f.player(m.SenderGUID)+": "+text))
		case 1:
			lines = append(lines, colored("ffffffff", f.player(m.SenderGUID)+" says: "+text))
		}
	}
	return lines
}

func (f *eventFeed) item(entry, count uint32, name string, quality uint32) string {
	if name == "" {
		if known, ok := f.itemNames[entry]; ok {
			name, quality = known.name, known.quality
		} else if recorded, q, ok := f.world.recordedItem(entry); ok {
			name, quality = recorded, q
		}
	} else {
		f.itemNames[entry] = feedItem{name, quality}
	}
	color := itemQualityColors[1]
	if name == "" {
		name = "item " + strconv.FormatUint(uint64(entry), 10)
	} else if int(quality) < len(itemQualityColors) {
		color = itemQualityColors[quality]
	}
	link := "|c" + color + "|Hitem:" + strconv.FormatUint(uint64(entry), 10) + ":0:0:0:0:0:0:0:0|h[" + plainChat(name) + "]|h|r"
	if count > 1 {
		link += "x" + strconv.FormatUint(uint64(count), 10)
	}
	return link
}

func money(copper uint64) string {
	var parts []string
	if g := copper / 10000; g != 0 {
		parts = append(parts, fmt.Sprintf("%d Gold", g))
	}
	if s := copper / 100 % 100; s != 0 {
		parts = append(parts, fmt.Sprintf("%d Silver", s))
	}
	if c := copper % 100; c != 0 || len(parts) == 0 {
		parts = append(parts, fmt.Sprintf("%d Copper", c))
	}
	return strings.Join(parts, ", ")
}

func choiceLabel(choice string) string {
	switch choice {
	case "need":
		return "Need"
	case "greed":
		return "Greed"
	case "disenchant":
		return "Disenchant"
	case "pass":
		return "Pass"
	}
	return choice
}

func offeredChoices(mask uint32) string {
	choices := []string{"Pass"}
	for bit, label := range []string{"", "Need", "Greed", "Disenchant"} {
		if bit != 0 && mask&(1<<bit) != 0 {
			choices = append(choices, label)
		}
	}
	return strings.Join(choices, "/")
}

func (f *eventFeed) pollLoot(ctx context.Context) []string {
	if f.lootMode != 2 {
		lines, ok := f.pollLootEvents(ctx)
		if ok || f.lootMode == 1 {
			return lines
		}
	}
	return f.pollLegacyLoot(ctx)
}

func (f *eventFeed) pollLootEvents(ctx context.Context) ([]string, bool) {
	var batch feedLootBatch
	params := map[string]any{"afterSequence": strconv.FormatUint(f.lootAfter, 10), "limit": 256}
	if f.lootSession != "" {
		params["sessionId"] = f.lootSession
	}
	err := f.b.readWithParams(ctx, "buddy-inventory.loot_events", params, &batch)
	var rpcError *liveRPCError
	if errors.As(err, &rpcError) && rpcError.code == -32601 && f.lootMode == 0 {
		log.Print("Event feed: loot_events unavailable on the watched client; using roll and loot state observations")
		f.lootMode = 2
		return nil, false
	}
	if err != nil {
		if rpcError != nil {
			f.lootSession, f.lootAfter, f.lootReady = "", 0, false
		}
		return nil, true
	}
	f.lootMode = 1
	if !f.lootReady {
		f.lootSession, f.lootAfter, f.lootReady = batch.SessionID, batch.LatestSequence, true
		return nil, true
	}
	f.lootAfter = batch.NextSequence
	if len(batch.Events) == 0 {
		return nil, true
	}
	f.refreshNames(ctx)
	var lines []string
	for _, e := range batch.Events {
		name, quality := "", uint32(0)
		if e.ItemTemplate {
			name, quality = e.ItemName, e.ItemQuality
		}
		if line := f.lootLine(e, f.item(e.ItemEntry, e.ItemCount, name, quality), f.item(e.ItemEntry, 1, name, quality)); line != "" {
			lines = append(lines, line)
		}
	}
	return lines, true
}

func (f *eventFeed) lootLine(e feedLootEvent, itemWithCount, item string) string {
	self := e.PlayerGUID == f.b.character.GUID
	switch e.Kind {
	case "roll_started":
		return colored(feedColorRoll, fmt.Sprintf("Loot roll started: %s (%s, %ds)", itemWithCount, offeredChoices(e.OfferedMask), (e.CountdownMs+500)/1000))
	case "roll_selected":
		if e.AutoPass {
			return colored(feedColorRoll, f.player(e.PlayerGUID)+" automatically passed on: "+item+" because they cannot loot that item.")
		}
		if e.Choice == "pass" {
			return colored(feedColorRoll, f.player(e.PlayerGUID)+" passed on: "+item)
		}
		return colored(feedColorRoll, f.player(e.PlayerGUID)+" has selected "+choiceLabel(e.Choice)+" for: "+item)
	case "roll_rolled":
		return colored(feedColorRoll, fmt.Sprintf("%s Roll - %d for %s by %s", choiceLabel(e.Choice), e.RollNumber, item, f.player(e.PlayerGUID)))
	case "roll_won":
		return colored(feedColorRoll, fmt.Sprintf("%s won: %s (%s %d)", f.player(e.PlayerGUID), item, choiceLabel(e.Choice), e.RollNumber))
	case "roll_all_passed":
		return colored(feedColorRoll, "Everyone passed on: "+item)
	case "item_received":
		verb := " receives loot: "
		if e.ItemCreated {
			verb = " creates: "
		}
		if self {
			verb = strings.Replace(strings.Replace(verb, "receives", "receive", 1), "creates", "create", 1)
			return colored(feedColorLoot, "You"+verb+itemWithCount+".")
		}
		return colored(feedColorLoot, f.player(e.PlayerGUID)+verb+itemWithCount+".")
	case "money":
		if e.MoneyShared {
			return colored(feedColorMoney, "Your share of the loot is "+money(uint64(e.MoneyCopper))+".")
		}
		return colored(feedColorMoney, "You loot "+money(uint64(e.MoneyCopper)))
	}
	return ""
}

// Older clients: offers and this body's own vote receipts come from rolls,
// realm outcomes from roll_results, and money and items from buddy-loot.state.
// Other members' individual votes and rolls need loot_events.
func (f *eventFeed) pollLegacyLoot(ctx context.Context) []string {
	var lines []string
	first := !f.legacyReady
	if first {
		f.legacyOffers, f.legacyVotes, f.legacyResults = map[uint64]bool{}, map[string]bool{}, map[uint64]bool{}
		f.legacyEntries = map[uint64]uint32{}
	}
	// Companions often vote within a second, so read offers on every tick.
	var results feedRollResults
	resultsOK := f.b.read(ctx, "buddy-inventory.roll_results", &results) == nil
	if resultsOK {
		for _, r := range results.Results {
			if len(f.legacyEntries) < 4096 {
				f.legacyEntries[r.RollGUID] = r.ItemEntry
			}
		}
	}
	{
		var rolls feedRollState
		if f.b.read(ctx, "buddy-inventory.rolls", &rolls) == nil {
			for _, m := range rolls.Metadata {
				if m.Name != "" {
					f.itemNames[m.ItemID] = feedItem{m.Name, m.Quality}
				}
			}
			for _, o := range rolls.Offers {
				if len(f.legacyEntries) < 4096 {
					f.legacyEntries[o.RollGUID] = o.ItemEntry
				}
				if !f.legacyOffers[o.RollGUID] {
					f.legacyOffers[o.RollGUID] = true
					if !first {
						lines = append(lines, colored(feedColorRoll, fmt.Sprintf("Loot roll started: %s (%s, %ds)",
							f.item(o.ItemEntry, o.ItemCount, "", 0), offeredChoices(o.OfferedMask), (o.RemainingMs+500)/1000)))
					}
				}
			}
			for _, r := range rolls.Receipts {
				if !r.ServerVoteObserved || f.legacyVotes[r.RequestID] {
					continue
				}
				f.legacyVotes[r.RequestID] = true
				if first {
					continue
				}
				item := "an item"
				if entry, ok := f.legacyEntries[r.RollGUID]; ok {
					item = f.item(entry, 1, "", 0)
				}
				lines = append(lines, colored(feedColorRoll, f.b.character.Name+" has selected "+choiceLabel(r.Choice)+" for: "+item))
			}
		}
	}
	if resultsOK {
		f.refreshNames(ctx)
		for _, r := range results.Results {
			if f.legacyResults[r.RollGUID] {
				continue
			}
			f.legacyResults[r.RollGUID] = true
			if first {
				continue
			}
			item := f.item(r.ItemEntry, 1, "", 0)
			if r.AllPassed {
				lines = append(lines, colored(feedColorRoll, "Everyone passed on: "+item))
			} else {
				lines = append(lines, colored(feedColorRoll, fmt.Sprintf("%s won: %s (%s %d)", f.player(r.WinnerGUID), item, choiceLabel(r.WinningChoice), r.RollNumber)))
			}
		}
	}
	var loot feedLootState
	if f.b.read(ctx, "buddy-loot.state", &loot) == nil {
		items := make([]string, len(loot.RecentItems))
		for i, it := range loot.RecentItems {
			items[i] = strconv.FormatUint(uint64(it.ItemID), 10) + "x" + strconv.FormatUint(uint64(it.Count), 10)
		}
		if !first {
			if loot.MoneyAwardedNotified > f.legacyMoney {
				lines = append(lines, colored(feedColorMoney, "You loot "+money(loot.MoneyAwardedNotified-f.legacyMoney)))
			}
			for _, i := range newRecentItems(f.legacyItems, items) {
				it := loot.RecentItems[i]
				lines = append(lines, colored(feedColorLoot, "You receive loot: "+f.item(it.ItemID, it.Count, "", 0)+"."))
			}
		}
		f.legacyMoney, f.legacyItems = loot.MoneyAwardedNotified, items
	}
	f.legacyReady = true
	return lines
}

// newRecentItems returns indexes of entries appended to a bounded recent list:
// the longest suffix of before that is a prefix of after marks the overlap.
func newRecentItems(before, after []string) []int {
	overlap := 0
	for n := min(len(before), len(after)); n > 0; n-- {
		if slicesEqual(before[len(before)-n:], after[:n]) {
			overlap = n
			break
		}
	}
	if overlap == 0 && len(before) == len(after) && slicesEqual(before, after) {
		return nil
	}
	out := make([]int, 0, len(after)-overlap)
	for i := overlap; i < len(after); i++ {
		out = append(out, i)
	}
	return out
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// recordedItem reads a realm item template the viewer already relayed:
// entry, class, subclass, sound override, then the NUL-terminated name, three
// more names, display ID and quality.
func (world *worldWire) recordedItem(entry uint32) (string, uint32, bool) {
	_, body, ok := world.recorded.lookup(opcode.CMSGItemQuerySingle, binary.LittleEndian.AppendUint32(nil, entry))
	if !ok || len(body) < 17 || binary.LittleEndian.Uint32(body) != entry {
		return "", 0, false
	}
	rest := body[16:]
	end := bytes.IndexByte(rest, 0)
	if end <= 0 {
		return "", 0, false
	}
	name := string(rest[:end])
	rest = rest[end+1:]
	for range 3 {
		next := bytes.IndexByte(rest, 0)
		if next < 0 {
			return name, 1, true
		}
		rest = rest[next+1:]
	}
	if len(rest) < 8 {
		return name, 1, true
	}
	return name, binary.LittleEndian.Uint32(rest[4:]), true
}
