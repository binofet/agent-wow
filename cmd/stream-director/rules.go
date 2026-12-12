package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"time"

	lua "github.com/yuin/gopher-lua"
)

// Agent is one character's public observations for a tick, as decoded JSON.
// A missing method or an unreachable client leaves its field nil.
type Agent struct {
	Name         string
	Faction      string
	Class        string
	GUID         string
	Port         int
	Status       any // buddy-actions.status
	Encounter    any // buddy-actions.encounter_observation
	Battleground any // buddy-battleground.state
}

type Scored struct {
	Score  float64
	Reason string
}

// Rules is the editable scoring file, loaded into its own Lua state. The file
// returns a table: settings (optional overrides of DefaultSettings) and
// score(agent, fleet) -> number, reason. Each agent carries a memory table
// that lasts until the file is reloaded, for rules that compare ticks.
type Rules struct {
	path     string
	modified time.Time
	size     int64
	state    *lua.LState
	score    *lua.LFunction
	memory   map[string]*lua.LTable
	Settings Settings
	Error    string // the last load or scoring error; the previous good rules stay in force
	LoadedAt time.Time
}

func LoadRules(path string) (*Rules, error) {
	rules := &Rules{path: path}
	if err := rules.load(); err != nil {
		return nil, err
	}
	return rules, nil
}

func (r *Rules) load() error {
	info, err := os.Stat(r.path)
	if err != nil {
		return err
	}
	// Only the safe base, table, string and math libraries: a rules file scores
	// observations and has no business with files or processes.
	state := lua.NewState(lua.Options{SkipOpenLibs: true})
	for _, library := range []struct {
		name string
		open lua.LGFunction
	}{{lua.BaseLibName, lua.OpenBase}, {lua.TabLibName, lua.OpenTable},
		{lua.StringLibName, lua.OpenString}, {lua.MathLibName, lua.OpenMath}} {
		state.Push(state.NewFunction(library.open))
		state.Push(lua.LString(library.name))
		state.Call(1, 0)
	}
	for _, name := range []string{"dofile", "loadfile", "load", "loadstring", "require"} {
		state.SetGlobal(name, lua.LNil)
	}
	fail := func(err error) error {
		state.Close()
		return fmt.Errorf("%s: %w", r.path, err)
	}
	if err := state.DoFile(r.path); err != nil {
		return fail(err)
	}
	table, ok := state.Get(-1).(*lua.LTable)
	if !ok {
		return fail(fmt.Errorf("the rules file must return a table with a score function"))
	}
	score, ok := table.RawGetString("score").(*lua.LFunction)
	if !ok {
		return fail(fmt.Errorf("the rules table has no score(agent, fleet) function"))
	}
	settings := DefaultSettings()
	if overrides, ok := table.RawGetString("settings").(*lua.LTable); ok {
		encoded, err := json.Marshal(fromLua(overrides))
		if err != nil {
			return fail(err)
		}
		if err := applySettings(&settings, encoded); err != nil {
			return fail(err)
		}
	}
	if err := settings.validate(); err != nil {
		return fail(err)
	}
	if r.state != nil {
		r.state.Close()
	}
	r.state, r.score, r.Settings, r.memory = state, score, settings, map[string]*lua.LTable{}
	r.modified, r.size, r.LoadedAt, r.Error = info.ModTime(), info.Size(), time.Now(), ""
	return nil
}

func applySettings(settings *Settings, encoded []byte) error {
	var values map[string]float64
	if err := json.Unmarshal(encoded, &values); err != nil {
		return fmt.Errorf("settings must be numbers: %w", err)
	}
	fields := map[string]*float64{"startScore": &settings.StartScore, "stopScore": &settings.StopScore,
		"swapMargin": &settings.SwapMargin, "lingerSeconds": &settings.LingerSeconds,
		"minClipSeconds": &settings.MinClipSeconds, "maxClipSeconds": &settings.MaxClipSeconds,
		"prerollSeconds": &settings.PrerollSeconds, "manualSeconds": &settings.ManualSeconds,
		"holdSeconds": &settings.HoldSeconds, "decayPerSecond": &settings.DecayPerSecond,
		"pollSeconds": &settings.PollSeconds, "liveGoneSeconds": &settings.LiveGoneSeconds,
		"lostSeconds": &settings.LostSeconds}
	for name, value := range values {
		switch name {
		case "baseline":
			settings.Baseline = int(value)
		case "extra":
			settings.Extra = int(value)
		default:
			field, ok := fields[name]
			if !ok {
				return fmt.Errorf("unknown setting %q", name)
			}
			*field = value
		}
	}
	return nil
}

// Reload picks up an edited rules file. A file that fails to load is reported
// and the rules already in force keep running.
func (r *Rules) Reload() bool {
	info, err := os.Stat(r.path)
	if err != nil {
		r.Error = err.Error()
		return false
	}
	if info.ModTime().Equal(r.modified) && info.Size() == r.size {
		return false
	}
	if err := r.load(); err != nil {
		r.Error, r.modified, r.size = err.Error(), info.ModTime(), info.Size()
		return false
	}
	return true
}

// Score runs the rules over every agent. One agent's error scores that agent
// zero and is reported; the others are still scored.
func (r *Rules) Score(now time.Time, agents []Agent) map[string]Scored {
	state := r.state
	fleet := state.NewTable()
	fleet.RawSetString("now", lua.LNumber(float64(now.UnixMilli())/1000))
	byName, byGUID := state.NewTable(), state.NewTable()
	tables := make([]*lua.LTable, len(agents))
	for index, agent := range agents {
		table := state.NewTable()
		table.RawSetString("name", lua.LString(agent.Name))
		table.RawSetString("faction", lua.LString(agent.Faction))
		table.RawSetString("class", lua.LString(agent.Class))
		table.RawSetString("guid", lua.LString(agent.GUID))
		table.RawSetString("port", lua.LNumber(agent.Port))
		table.RawSetString("status", toLua(state, agent.Status))
		table.RawSetString("encounter", toLua(state, agent.Encounter))
		table.RawSetString("battleground", toLua(state, agent.Battleground))
		memory := r.memory[agent.Name]
		if memory == nil {
			memory = state.NewTable()
			r.memory[agent.Name] = memory
		}
		table.RawSetString("memory", memory)
		byName.RawSetString(agent.Name, table)
		if agent.GUID != "" {
			byGUID.RawSetString(agent.GUID, table)
		}
		tables[index] = table
	}
	fleet.RawSetString("agents", byName)
	fleet.RawSetString("byGuid", byGUID)

	result := make(map[string]Scored, len(agents))
	r.Error = ""
	for index, agent := range agents {
		err := state.CallByParam(lua.P{Fn: r.score, NRet: 2, Protect: true}, tables[index], fleet)
		if err != nil {
			r.Error = fmt.Sprintf("%s: %v", agent.Name, err)
			result[agent.Name] = Scored{Reason: "rules_error"}
			state.SetTop(0)
			continue
		}
		score, _ := state.Get(-2).(lua.LNumber)
		reason, _ := state.Get(-1).(lua.LString)
		state.Pop(2)
		value := float64(score)
		if math.IsNaN(value) || math.IsInf(value, 0) {
			value = 0
		}
		result[agent.Name] = Scored{Score: value, Reason: string(reason)}
	}
	return result
}

func (r *Rules) Close() {
	if r.state != nil {
		r.state.Close()
	}
}

// toLua converts decoded JSON. Object keys stay strings (GUIDs are not
// numbers), arrays become 1-based sequences.
func toLua(state *lua.LState, value any) lua.LValue {
	switch typed := value.(type) {
	case nil:
		return lua.LNil
	case bool:
		return lua.LBool(typed)
	case float64:
		return lua.LNumber(typed)
	case json.Number:
		number, _ := typed.Float64()
		return lua.LNumber(number)
	case string:
		return lua.LString(typed)
	case []any:
		table := state.CreateTable(len(typed), 0)
		for _, item := range typed {
			table.Append(toLua(state, item))
		}
		return table
	case map[string]any:
		table := state.CreateTable(0, len(typed))
		for key, item := range typed {
			table.RawSetString(key, toLua(state, item))
		}
		return table
	}
	return lua.LNil
}

func fromLua(value lua.LValue) any {
	switch typed := value.(type) {
	case lua.LBool:
		return bool(typed)
	case lua.LNumber:
		return float64(typed)
	case lua.LString:
		return string(typed)
	case *lua.LTable:
		if length := typed.Len(); length > 0 {
			items := make([]any, 0, length)
			for index := 1; index <= length; index++ {
				items = append(items, fromLua(typed.RawGetInt(index)))
			}
			return items
		}
		object := map[string]any{}
		typed.ForEach(func(key, item lua.LValue) { object[key.String()] = fromLua(item) })
		return object
	}
	return nil
}

func sortedNames[V any](values map[string]V) []string {
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
