package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decode(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

// player builds one encounter_observation player row.
func player(guid string, race int, health int, x float64, extra string) string {
	return `"` + guid + `":{"guid":"` + guid + `","alive":true,"mapId":489,"raceId":` + itoa(race) +
		`,"health":` + itoa(health) + `,"maxHealth":1000,"x":` + ftoa(x) + `,"y":1450,"z":350` + extra + `}`
}

func itoa(value int) string     { encoded, _ := json.Marshal(value); return string(encoded) }
func ftoa(value float64) string { encoded, _ := json.Marshal(value); return string(encoded) }
func encounter(self, players, support string) string {
	return `{"selfGuid":"` + self + `","players":{` + players + `},"targets":{},"support":{` + support + `}}`
}

func shippedRules(t *testing.T) *Rules {
	t.Helper()
	rules, err := LoadRules("rules.lua")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rules.Close)
	return rules
}

func TestShippedRulesRankTheSuggestedSignals(t *testing.T) {
	rules := shippedRules(t)
	now := time.Unix(1_800_000_000, 0)
	orc, human := 2, 1
	agents := []Agent{
		{Name: "Idle", GUID: "1", Encounter: decode(t, encounter("1", player("1", orc, 1000, 1000, ""), ""))},
		{Name: "Carrier", GUID: "2", Encounter: decode(t, encounter("2", player("2", orc, 1000, 1200, ""),
			`"playerAuras":[{"targetGuid":"2","auras":[{"spellId":23335}]}]`))},
		{Name: "Escort", GUID: "3", Encounter: decode(t, encounter("3", player("3", orc, 1000, 1210, ""), ""))},
		{Name: "Duel", GUID: "4", Encounter: decode(t, encounter("4",
			player("4", orc, 300, 1400, "")+","+player("90", human, 900, 1410, ""), ""))},
		{Name: "Outnumbered", GUID: "5", Encounter: decode(t, encounter("5",
			player("5", orc, 900, 1540, "")+","+player("91", human, 900, 1545, "")+","+player("92", human, 200, 1550, ""), ""))},
		{Name: "Far", GUID: "6", Encounter: decode(t, encounter("6",
			player("6", orc, 900, 1000, "")+","+player("93", human, 900, 1300, ""), ""))},
		{Name: "Silent", GUID: "7"},
	}
	// The carrier is scored first, so its escort sees it on the same tick.
	scores := rules.Score(now, agents)
	if rules.Error != "" {
		t.Fatal(rules.Error)
	}
	expect := func(name string, minimum, maximum float64, words ...string) {
		t.Helper()
		got := scores[name]
		if got.Score < minimum || got.Score > maximum {
			t.Errorf("%s scored %.0f (%s), want %.0f..%.0f", name, got.Score, got.Reason, minimum, maximum)
		}
		for _, word := range words {
			if !strings.Contains(got.Reason, word) {
				t.Errorf("%s reason %q lacks %q", name, got.Reason, word)
			}
		}
	}
	settings := rules.Settings
	expect("Idle", 0, settings.StopScore-1)
	expect("Silent", 0, 0, "no observation")
	expect("Far", 0, settings.StopScore-1) // an enemy 300 yards away is not a fight
	expect("Carrier", 100, 1000, "carrying the Alliance flag")
	expect("Escort", settings.StopScore, 99, "near flag carrier Carrier")
	expect("Duel", settings.StartScore, 99, "fighting players", "duel", "low health")
	expect("Outnumbered", settings.StartScore, 1000, "outnumbered 1v2", "Alliance flag room")
	if !(scores["Carrier"].Score > scores["Outnumbered"].Score && scores["Outnumbered"].Score > scores["Idle"].Score) {
		t.Errorf("ranking is wrong: %+v", scores)
	}
}

func TestKillingBlowScoresForAWhileThroughAgentMemory(t *testing.T) {
	rules := shippedRules(t)
	now := time.Unix(1_800_000_000, 0)
	agent := func(blows int) []Agent {
		return []Agent{{Name: "Grukmar", GUID: "97",
			Encounter:    decode(t, encounter("97", player("97", 2, 1000, 1000, ""), "")),
			Battleground: decode(t, `{"scoreboard":{"known":true,"players":[{"guid":"97","killingBlows":`+itoa(blows)+`}]}}`)}}
	}
	quiet := rules.Score(now, agent(3))["Grukmar"].Score
	blow := rules.Score(now.Add(2*time.Second), agent(4))["Grukmar"]
	if blow.Score < quiet+30 || !strings.Contains(blow.Reason, "killing blow") {
		t.Fatalf("a new killing blow should score: %+v (quiet %.0f)", blow, quiet)
	}
	if later := rules.Score(now.Add(12*time.Second), agent(4))["Grukmar"]; later.Score != blow.Score {
		t.Fatalf("the blow still counts ten seconds later: %+v", later)
	}
	if after := rules.Score(now.Add(40*time.Second), agent(4))["Grukmar"]; after.Score != quiet {
		t.Fatalf("the blow stops counting: %+v", after)
	}
}

func TestRulesFileIsReloadedAndABrokenEditKeepsTheOldRules(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rules.lua")
	write := func(text string, age time.Duration) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(age)
		os.Chtimes(path, stamp, stamp)
	}
	write(`return { settings = { baseline = 2, extra = 1 }, score = function(agent) return 7, "seven" end }`, -3*time.Second)
	rules, err := LoadRules(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rules.Close()
	agents := []Agent{{Name: "A"}}
	if got := rules.Score(time.Now(), agents)["A"]; got != (Scored{7, "seven"}) || rules.Settings.Baseline != 2 || rules.Settings.Extra != 1 {
		t.Fatalf("got %+v %+v", got, rules.Settings)
	}
	if rules.Reload() {
		t.Fatal("an unchanged file must not reload")
	}
	write(`return { score = function(agent, fleet) return 40 + fleet.now * 0, agent.name end }`, -2*time.Second)
	if !rules.Reload() || rules.Settings.Baseline != DefaultSettings().Baseline {
		t.Fatalf("the edit was not picked up: %+v %s", rules.Settings, rules.Error)
	}
	if got := rules.Score(time.Now(), agents)["A"]; got != (Scored{40, "A"}) {
		t.Fatalf("got %+v", got)
	}
	for _, broken := range []string{`return { score = `, `return 5`, `return { settings = { stopScore = 99 }, score = function() end }`,
		`return { settings = { nonsense = 1 }, score = function() end }`, `os.execute("true") return { score = function() end }`} {
		write(broken, -time.Second)
		if rules.Reload() || rules.Error == "" {
			t.Fatalf("a broken edit was accepted: %s", broken)
		}
		if got := rules.Score(time.Now(), agents)["A"]; got.Score != 40 {
			t.Fatalf("the previous rules must stay in force after %q: %+v", broken, got)
		}
		os.Chtimes(path, time.Now().Add(time.Duration(len(broken))*time.Second), time.Now())
	}
	// A rule that fails for one agent scores it zero and still scores the rest.
	write(`return { score = function(agent) if agent.name == "A" then error("boom") end return 9, "ok" end }`, time.Hour)
	if !rules.Reload() {
		t.Fatal(rules.Error)
	}
	scores := rules.Score(time.Now(), []Agent{{Name: "A"}, {Name: "B"}})
	if scores["A"].Score != 0 || scores["B"].Score != 9 || !strings.Contains(rules.Error, "boom") {
		t.Fatalf("got %+v error %q", scores, rules.Error)
	}
}
