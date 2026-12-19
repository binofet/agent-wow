package policyrecord

import (
	"encoding/json"
	"math"
	"sort"
	"strconv"
)

// Encounter converts the harness's encounter observation (the protojson object
// a Lua policy receives) and a Lua action object into the canonical schema,
// keeping the episode slot tables. It is not safe for concurrent use.
type Encounter struct {
	Units  *UnitSlots
	Spells *SpellSlots
	self   uint64
}

func NewEncounter(unitSlots int) *Encounter {
	return &Encounter{Units: NewUnitSlots(unitSlots), Spells: NewSpellSlots()}
}

func obj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func list(v any) []any         { l, _ := v.([]any); return l }
func flag(m map[string]any, key string) bool {
	b, _ := m[key].(bool)
	return b
}

func num(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	}
	return 0, false
}

func guidOf(v any) uint64 {
	switch n := v.(type) {
	case string:
		g, _ := strconv.ParseUint(n, 10, 64)
		return g
	case json.Number:
		g, _ := strconv.ParseUint(n.String(), 10, 64)
		return g
	case float64:
		if n > 0 && n < 1<<53 {
			return uint64(n)
		}
	}
	return 0
}

func u32p(m map[string]any, key string, known bool) *uint32 {
	n, ok := num(m[key])
	if !known || !ok {
		return nil
	}
	v := uint32(n)
	return &v
}

func u64p(m map[string]any, key string, known bool) *uint64 {
	n, ok := num(m[key])
	if !known || !ok {
		return nil
	}
	v := uint64(n)
	return &v
}

func f64p(m map[string]any, key string) *float64 {
	if n, ok := num(m[key]); ok {
		return &n
	}
	return nil
}

func boolp(m map[string]any, key string, known bool) *bool {
	if !known {
		return nil
	}
	v := flag(m, key)
	return &v
}

func ptr[T any](v T) *T { return &v }

// protojson with EmitUnpopulated omits unset proto3 optional fields and emits
// plain zero values, so plain fields need their *_known flag and optional
// fields are known exactly when present.
func present(m map[string]any, key string) bool { _, ok := m[key]; return ok }

func (e *Encounter) slot(tick uint64, guid uint64, nowMs int64) *int {
	if guid == 0 {
		return nil
	}
	if slot, ok := e.Units.Assign(tick, guid, nowMs); ok {
		return &slot
	}
	return nil
}

func (e *Encounter) lookup(guid uint64) *int {
	if slot, ok := e.Units.Lookup(guid); ok && guid != 0 {
		return &slot
	}
	return nil
}

func pose(m map[string]any) *[3]float64 {
	if !flag(m, "positionKnown") {
		return nil
	}
	x, _ := num(m["x"])
	y, _ := num(m["y"])
	z, _ := num(m["z"])
	return &[3]float64{x, y, z}
}

func relative(from, to *[3]float64) (*[3]float64, *float64) {
	if from == nil || to == nil {
		return nil, nil
	}
	rel := [3]float64{round(to[0] - from[0]), round(to[1] - from[1]), round(to[2] - from[2])}
	dist := round(math.Sqrt(rel[0]*rel[0] + rel[1]*rel[1] + rel[2]*rel[2]))
	return &rel, &dist
}

func round(v float64) float64 { return math.Round(v*1000) / 1000 }

func sortedGUIDs(m map[string]any) []uint64 {
	out := make([]uint64, 0, len(m))
	for key, value := range m {
		guid := guidOf(obj(value)["guid"])
		if guid == 0 {
			guid = guidOf(key)
		}
		if guid != 0 {
			out = append(out, guid)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func byGUID(m map[string]any) map[uint64]map[string]any {
	out := make(map[uint64]map[string]any, len(m))
	for key, value := range m {
		row := obj(value)
		guid := guidOf(row["guid"])
		if guid == 0 {
			guid = guidOf(key)
		}
		out[guid] = row
	}
	return out
}

func (e *Encounter) playerUnit(slot int, p map[string]any, selfPos *[3]float64) Unit {
	u := Unit{Slot: slot}
	u.Class = u32p(p, "classId", flag(p, "classKnown"))
	u.Race = u32p(p, "raceId", flag(p, "raceKnown"))
	u.Level = u32p(p, "level", flag(p, "levelKnown"))
	u.HP = u32p(p, "health", flag(p, "healthKnown"))
	u.HPMax = u32p(p, "maxHealth", flag(p, "healthKnown"))
	u.PowerType = u32p(p, "powerType", flag(p, "powerKnown"))
	u.Power = u32p(p, "power", flag(p, "powerKnown"))
	u.PowerMax = u32p(p, "maxPower", flag(p, "powerKnown"))
	u.Alive = boolp(p, "alive", flag(p, "aliveKnown") && present(p, "alive"))
	u.Pos = pose(p)
	if u.Pos != nil {
		u.Facing = f64p(p, "orientation")
		u.PosAgeMs = u64p(p, "positionAgeMs", flag(p, "positionAgeKnown"))
	}
	u.Moving = boolp(p, "moving", flag(p, "movementKnown"))
	u.InCombat = boolp(p, "inCombat", flag(p, "combatKnown"))
	u.Reach = nil
	if flag(p, "combatReachKnown") {
		u.Reach = f64p(p, "combatReach")
	}
	if slot != 0 {
		u.Rel, u.Dist = relative(selfPos, u.Pos)
	}
	return u
}

// Observe builds one tick's canonical observation and returns the slot
// changes it caused, which must be written before the row.
func (e *Encounter) Observe(tick uint64, tMs int64, raw map[string]any) (*Observation, []SlotRecord) {
	o := &Observation{Tick: tick, TMs: tMs, Units: []Unit{}, Spells: []Spell{}, Zones: []Zone{}}
	o.Known.Viewpoint = "self"
	self := guidOf(raw["selfGuid"])
	e.self = self
	e.Units.Assign(tick, self, tMs) // slot 0 on the first tick
	if present(raw, "mapId") {
		o.Map = u32p(raw, "mapId", true)
	}
	players := byGUID(obj(raw["players"]))
	hostiles := byGUID(obj(raw["hostilePlayers"]))
	targets := byGUID(obj(raw["targets"]))
	navigation := obj(raw["navigation"])
	owner := guidOf(navigation["ownerGuid"])
	party := obj(raw["party"])
	group := obj(party["group"])

	// Deterministic first-sight order: owner, party in list order, then the
	// remaining players and creatures by GUID.
	order := []uint64{}
	seen := map[uint64]bool{self: true}
	add := func(guid uint64) {
		if guid != 0 && !seen[guid] {
			seen[guid] = true
			order = append(order, guid)
		}
	}
	add(owner)
	inParty := map[uint64]bool{}
	for _, member := range list(group["members"]) {
		guid := guidOf(obj(member)["guid"])
		inParty[guid] = true
		add(guid)
	}
	for _, guid := range sortedGUIDs(obj(raw["players"])) {
		add(guid)
	}
	// Enemy players are separate EncounterPlayer rows. Allocate their slots
	// before resolving casts, without displacing party or friendly rows.
	for _, guid := range sortedGUIDs(obj(raw["hostilePlayers"])) {
		if players[guid] == nil {
			players[guid] = hostiles[guid]
			add(guid)
		}
	}
	creatures := []uint64{}
	for _, guid := range sortedGUIDs(obj(raw["targets"])) {
		if flag(targets[guid], "present") && players[guid] == nil {
			creatures = append(creatures, guid)
			add(guid)
		}
	}
	complete := flag(raw, "nearbyCreaturesComplete")
	for _, guid := range order {
		if _, ok := e.Units.Assign(tick, guid, tMs); !ok {
			complete = false
			o.Known.UnitsOmitted++
		}
	}
	e.Units.Sweep(tick, tMs)
	o.Known.UnitsComplete = &complete

	selfRow := players[self]
	o.Self = e.playerUnit(0, selfRow, nil)
	selfPos := o.Self.Pos
	if selfRow != nil {
		o.Self.Swimming = boolp(selfRow, "swimming", flag(selfRow, "movementKnown"))
		o.Self.ComboPoints = u32p(selfRow, "comboPoints", flag(selfRow, "comboKnown"))
		if present(selfRow, "groundRunSpeed") {
			o.Self.RunSpeed = f64p(selfRow, "groundRunSpeed")
		}
		if present(selfRow, "selectedTargetGuid") {
			o.Self.Target = e.lookup(guidOf(selfRow["selectedTargetGuid"]))
		}
		// The body's own cast and global cooldown, carried exactly as the
		// tick's observation reported them. Absent stays absent (nil): a
		// recorded zero is a real observed zero, never an invented one.
		if cast := obj(selfRow["casting"]); cast != nil {
			if spell, ok := num(cast["spellId"]); ok && spell != 0 {
				o.Self.Casting = &Cast{Spell: uint32(spell), RemainingMs: u32p(cast, "remainingMs", true), Target: e.lookup(guidOf(cast["targetGuid"]))}
			}
		}
		o.Self.GCDMs = u32p(selfRow, "gcdRemainingMs", true)
	}
	support := obj(raw["support"])
	if recovery := obj(support["controlRecovery"]); flag(recovery, "fleeingKnown") {
		o.Self.Fleeing = boolp(recovery, "fleeing", true)
	}

	marks := map[uint64]uint32{}
	raidTargets := obj(party["raidTargets"])
	for _, mark := range list(raidTargets["marks"]) {
		if icon, ok := num(obj(mark)["icon"]); ok {
			marks[guidOf(obj(mark)["targetGuid"])] = uint32(icon)
		}
	}
	if raidTargets != nil {
		o.Known.MarksComplete = boolp(raidTargets, "complete", true)
	}
	engagement := byGUID(nil)
	for key, value := range obj(raw["engagement"]) {
		engagement[guidOf(key)] = obj(value)
	}

	auras := map[uint64]*[]Aura{}
	for _, entry := range list(support["playerAuras"]) {
		row := obj(entry)
		guid := guidOf(row["targetGuid"])
		out := []Aura{}
		for _, a := range list(row["auras"]) {
			out = append(out, e.aura(obj(a)))
		}
		auras[guid] = &out
		if slot := e.lookup(guid); slot != nil && flag(row, "complete") {
			o.Known.AurasComplete = append(o.Known.AurasComplete, *slot)
		}
	}
	o.Self.Auras = auras[self]

	for _, guid := range order {
		slot := e.lookup(guid)
		if slot == nil {
			continue
		}
		if p := players[guid]; p != nil {
			u := e.playerUnit(*slot, p, selfPos)
			u.Kind = "player"
			if inParty[guid] {
				u.Kind = "party"
			} else if hostiles[guid] != nil {
				u.Hostile = ptr(true)
			}
			u.IsOwner = guid == owner
			if present(p, "selectedTargetGuid") {
				u.Target = e.lookup(guidOf(p["selectedTargetGuid"]))
			}
			if cast := obj(p["casting"]); cast != nil && flag(p, "present") {
				if spell, ok := num(cast["spellId"]); ok && spell > 0 {
					u.Casting = &Cast{Spell: uint32(spell), RemainingMs: u32p(cast, "remainingMs", true)}
					target := guidOf(cast["targetGuid"])
					if target == self || flag(players[target], "present") || flag(targets[target], "present") {
						u.Casting.Target = e.lookup(target)
					}
				}
			}
			u.Auras = auras[guid]
			if mark, ok := marks[guid]; ok {
				u.Mark = &mark
			}
			o.Units = append(o.Units, u)
			continue
		}
		c := targets[guid]
		if c == nil {
			// A party member with no player row this tick: identity only.
			if inParty[guid] || guid == owner {
				o.Units = append(o.Units, Unit{Slot: *slot, Kind: "party", IsOwner: guid == owner})
			}
			continue
		}
		u := Unit{Slot: *slot, Kind: "creature"}
		u.Entry = u32p(c, "entry", true)
		u.Level = u32p(c, "level", flag(c, "levelKnown") && present(c, "level"))
		u.HP = u32p(c, "health", flag(c, "healthKnown"))
		u.HPMax = u32p(c, "maxHealth", flag(c, "healthKnown"))
		u.Alive = boolp(c, "alive", flag(c, "aliveKnown") && present(c, "alive"))
		u.Pos = pose(c)
		if u.Pos != nil {
			u.Facing = f64p(c, "orientation")
			if present(c, "positionAgeMs") {
				u.PosAgeMs = u64p(c, "positionAgeMs", true)
			}
		}
		u.Rel, u.Dist = relative(selfPos, u.Pos)
		if present(c, "movementFlags") {
			flags, _ := num(c["movementFlags"])
			u.Moving = ptr(flags != 0 || flag(obj(c["trajectory"]), "known"))
		}
		attack := obj(c["attackObservation"])
		if flag(attack, "targetKnown") {
			u.Target = e.lookup(guidOf(attack["targetGuid"]))
		}
		if flag(attack, "victimKnown") {
			u.Attacking = e.lookup(guidOf(attack["victimGuid"]))
			u.AttackAgeMs = u64p(attack, "ageMs", true)
		} else if engaged := engagement[guid]; engaged != nil {
			u.Attacking = e.lookup(guidOf(engaged["victimGuid"]))
			u.AttackAgeMs = u64p(engaged, "ageMs", true)
		}
		if cast := obj(c["activeCast"]); cast != nil {
			if spell, ok := num(cast["spellId"]); ok && spell != 0 {
				u.Casting = &Cast{Spell: uint32(spell), RemainingMs: u32p(cast, "remainingMs", true), Target: e.lookup(guidOf(cast["targetGuid"]))}
			}
		}
		if visible := obj(c["visibleAuras"]); visible != nil {
			out := []Aura{}
			for _, a := range list(visible["slots"]) {
				out = append(out, e.aura(obj(a)))
			}
			u.Auras = &out
			if flag(visible, "complete") {
				o.Known.AurasComplete = append(o.Known.AurasComplete, *slot)
			}
		}
		if mark, ok := marks[guid]; ok {
			u.Mark = &mark
		}
		u.Attackable = boolp(c, "attackable", true)
		if present(c, "factionTemplateHostileToSelf") {
			u.Hostile = boolp(c, "factionTemplateHostileToSelf", true)
		}
		if present(c, "combatReach") {
			u.Reach = f64p(c, "combatReach")
		}
		u.Ext = map[string]any{}
		for _, key := range []string{"unitFlags", "factionTemplate", "npcFlags", "dynamicFlags", "protected", "meleeReady", "distanceToSelfObserved"} {
			if value, ok := c[key]; ok && value != false && value != float64(0) {
				u.Ext[key] = value
			}
		}
		if len(u.Ext) == 0 {
			u.Ext = nil
		}
		o.Units = append(o.Units, u)
	}
	sort.Slice(o.Units, func(i, j int) bool { return o.Units[i].Slot < o.Units[j].Slot })

	spells := obj(raw["spells"])
	ids := make([]uint32, 0, len(spells))
	rows := map[uint32]map[string]any{}
	for key, value := range spells {
		id, err := strconv.ParseUint(key, 10, 32)
		if row := obj(value); err == nil && flag(row, "known") {
			ids = append(ids, uint32(id))
			rows[uint32(id)] = row
		}
	}
	e.Spells.AssignSorted(tick, ids)
	for _, id := range ids {
		row := rows[id]
		slot, _ := e.Spells.Lookup(id)
		s := Spell{Slot: slot, ID: id, Ready: boolp(row, "ready", true), Available: boolp(row, "available", true)}
		// The spell's own cooldown deadline as the tick observed it, carried
		// exactly. Absent stays absent; a recorded zero is real.
		s.RemainingMs = u32p(row, "cooldownRemainingMs", true)
		if flag(row, "metadataKnown") {
			s.Cost = u64p(row, "cost", true)
			if pt, ok := num(row["powerType"]); ok {
				s.PowerType = ptr(int(pt))
			}
			s.CastMs = u32p(row, "castTimeMs", true)
			s.RangeMin, s.RangeMax = f64p(row, "minRange"), f64p(row, "maxRange")
			s.CooldownMs, s.GCDMs = u32p(row, "cooldownMs", true), u32p(row, "globalCooldownMs", true)
		}
		s.Ext = map[string]any{}
		for _, key := range []string{"capability", "targetRule", "familyId", "rank", "requiresBehind", "requiresStealth", "requiresFacing"} {
			if value, ok := row[key]; ok && value != false && value != float64(0) && value != "" {
				s.Ext[key] = value
			}
		}
		o.Spells = append(o.Spells, s)
	}
	sort.Slice(o.Spells, func(i, j int) bool { return o.Spells[i].Slot < o.Spells[j].Slot })
	o.Known.Spellbook = "none"
	if flag(raw, "spellbookKnown") {
		o.Known.Spellbook = "full"
	}

	for _, entry := range list(raw["groundEffects"]) {
		g := obj(entry)
		x, _ := num(g["x"])
		y, _ := num(g["y"])
		z, _ := num(g["z"])
		spell, _ := num(g["spellId"])
		radius, _ := num(g["radiusYards"])
		zone := Zone{Spell: uint32(spell), Caster: e.lookup(guidOf(g["casterGuid"])), Pos: [3]float64{x, y, z}, Radius: radius}
		zone.Rel, _ = relative(selfPos, &zone.Pos)
		o.Zones = append(o.Zones, zone)
	}
	o.Known.Zones = ptr(flag(raw, "groundEffectsSupported") && !flag(raw, "groundEffectsOverflow"))

	if messages := list(party["messages"]); len(messages) != 0 {
		m := obj(messages[len(messages)-1])
		seq, _ := m["sequence"].(string)
		o.Orders = &Orders{Party: &Order{Seq: seq, From: e.lookup(guidOf(m["senderGuid"])), Value: m["fields"]}}
	}
	return o, append(e.Units.Drain(), e.Spells.Drain()...)
}

func (e *Encounter) aura(a map[string]any) Aura {
	spell, _ := num(a["spellId"])
	out := Aura{Spell: uint32(spell), Caster: e.lookup(guidOf(a["casterGuid"]))}
	if flag(a, "durationKnown") {
		out.RemainingMs = u32p(a, "remainingMs", true)
	}
	if present(a, "positive") {
		positive := flag(a, "positive") && !flag(a, "negative")
		out.Positive = &positive
	}
	if dispel, ok := num(a["dispelType"]); ok {
		out.Dispel = uint32(dispel)
	}
	for _, kind := range list(a["auraTypes"]) {
		if n, ok := num(kind); ok {
			out.Types = append(out.Types, uint32(n))
		}
	}
	return out
}

var spellCapabilities = map[string]bool{
	"cast_spell": true, "heal": true, "offense": true, "buff": true, "cleanse": true, "interrupt": true,
	"polymorph": true, "sap": true, "cast_self": true, "fear_break": true, "resurrect": true, "create_item": true,
}

// InActionSpace reports whether a Lua action is one the canonical action can
// express: a spell press, attack, cancel, target selection or movement. The
// rest (movement ownership leases, loot rolls, party messages, equipment and
// so on) are recorded as "aux" buttons, and an attached policy has no way to
// name them.
func InActionSpace(action map[string]any) bool {
	capability, _ := action["capability"].(string)
	switch capability {
	case "melee_start", "melee_stop", "cancel_spell", "dismount_ground", "select_target", "approach_target",
		"stop_movement", "move_body", "travel_to", "movement_points_step", "follow":
		return true
	}
	return spellCapabilities[capability]
}

// Action maps a Lua action object to the canonical action. A nil action is
// "no press, no movement change". The original object is kept in Raw.
// selfPos, when known, turns absolute points into body-relative ones.
func (e *Encounter) Action(tick uint64, action map[string]any, selfPos *[3]float64) (Action, []SlotRecord) {
	out := Action{Button: Button{Kind: "none"}, Target: Target{Kind: "keep"}, Move: Move{Intent: &Intent{Kind: "keep"}}}
	if action == nil {
		return out, nil
	}
	out.Raw, _ = json.Marshal(action)
	capability, _ := action["capability"].(string)
	target := guidOf(action["targetGuid"])
	setTarget := func() {
		switch {
		case target == 0:
		case target == e.self:
			out.Target = Target{Kind: "self"}
		default:
			out.Target = Target{Kind: "unit", Slot: e.lookup(target)}
		}
	}
	switch {
	case spellCapabilities[capability]:
		out.Button.Kind = "spell"
		if id, ok := num(action["spellId"]); ok && id >= 1 {
			out.Button.ID = uint32(id)
			out.Button.Slot = ptr(e.Spells.Assign(tick, uint32(id)))
		}
		if capability == "cast_self" || capability == "fear_break" || capability == "create_item" {
			out.Target = Target{Kind: "self"}
		}
		targets := obj(action["targets"])
		if guid := guidOf(targets["objectGuid"]); target == 0 && guid != 0 {
			target = guid
		}
		setTarget()
		if destination := obj(targets["destination"]); destination != nil {
			x, _ := num(destination["x"])
			y, _ := num(destination["y"])
			z, _ := num(destination["z"])
			point := [3]float64{x, y, z}
			out.Target = Target{Kind: "ground", Rel: &point}
			if rel, _ := relative(selfPos, &point); rel != nil {
				out.Target.Rel = rel
			}
		}
	case capability == "melee_start":
		out.Button.Kind = "attack"
		setTarget()
	case capability == "melee_stop":
		out.Button.Kind = "stop_attack"
	case capability == "cancel_spell" || capability == "dismount_ground":
		out.Button.Kind = "cancel"
		if id, ok := num(action["spellId"]); ok && id >= 1 {
			out.Button.ID = uint32(id)
		}
		if capability == "dismount_ground" {
			out.Button.Aux = capability
		}
	case capability == "select_target":
		setTarget()
	case capability == "approach_target":
		if flag(action, "stop") {
			out.Move.Intent = &Intent{Kind: "hold"}
			break
		}
		out.Move.Intent = &Intent{Kind: "to_unit", Slot: e.lookup(target), Range: f64p(action, "rangeYards"),
			MinRange: f64p(action, "minRangeYards"), Behind: flag(action, "behind"), LOS: flag(action, "requireLos")}
	case capability == "stop_movement":
		out.Move.Intent = &Intent{Kind: "hold"}
	case capability == "move_body":
		intent := &Intent{Kind: "step", Bearing: f64p(action, "bearingRadians"), Jump: flag(action, "jump")}
		if ms, ok := num(action["durationMs"]); ok {
			intent.Ms = ptr(uint32(ms))
		}
		intent.Back = action["landing"] == "backpedal"
		out.Move.Intent = intent
	case capability == "travel_to" || capability == "movement_points_step":
		intent := &Intent{Kind: "to_point"}
		if _, ok := num(action["x"]); ok {
			x, _ := num(action["x"])
			y, _ := num(action["y"])
			z, _ := num(action["z"])
			point := [3]float64{x, y, z}
			intent.Rel = &point
			if rel, _ := relative(selfPos, &point); rel != nil {
				intent.Rel = rel
			}
		}
		out.Move.Intent = intent
	case capability == "follow":
		out.Move.Intent = &Intent{Kind: "follow"}
	default:
		out.Button = Button{Kind: "aux", Aux: capability}
	}
	return out, e.Spells.Drain()
}
