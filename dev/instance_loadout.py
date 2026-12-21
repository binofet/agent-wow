"""Read-only checks for the five Dire Maul West roles before starting the run clock."""

CLASSES = {"tank": 1, "healer": 5, "mage": 8, "rogue": 4, "warlock": 9}


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def count(x, limit=2**32):
    return type(x) is int and 0 < x < limit


def positive_id(x):
    return (isinstance(x, str) and 0 < len(x) <= 20 and x.isascii()
            and x.isdecimal() and x[0] != "0" and int(x) < 2**64)


def indexed(rows, key, size):
    require(isinstance(rows, list) and len(rows) == size, f"incomplete {key} list")
    result = {}
    for row in rows:
        i = row.get(key, 0)
        require(type(i) is int and 0 <= i < size and i not in result, f"invalid {key}")
        result[i] = row
    return result


def equipped(slot):
    require(slot.get("slotKnown") is True, "unknown equipment slot")
    gid = slot.get("itemGuid", "0")
    if gid == "0":
        require(not slot.get("entry") and not slot.get("stackCount"), "occupied slot with no GUID")
        return None
    require(positive_id(gid) and slot.get("metadataKnown") is True and count(slot.get("entry"))
            and count(slot.get("stackCount")), "unknown equipped item")
    current, maximum = slot.get("durability", 0), slot.get("maxDurability", 0)
    # Jewelry and shirts can have known zero maximum. Missing durability
    # observations are different from a witnessed non-durable item.
    require(slot.get("durabilityKnown") is True and type(current) is type(maximum) is int
            and (current == maximum == 0 or 0 < current <= maximum), "broken or unknown durability")
    return gid, slot["entry"], slot["stackCount"], current, maximum


def weapon(slot, templates, types):
    item = equipped(slot)
    require(item and item[2] == 1 and item[3] > 0, "missing weapon or unknown durability")
    template = templates[str(item[1])]
    require(template["available"] is True and template["itemId"] == item[1]
            and template["itemClass"] == 2 and template["inventoryType"] in types,
            "incompatible weapon template")
    return template


def stacks(view):
    result = {}
    for bag, row in indexed(view["inventoryBags"], "bag", 5).items():
        require(row.get("slotKnown") is True, "unknown bag")
        if bag and row.get("containerGuid", "0") == "0":
            require(not row.get("slots") and not row.get("slotCount"), "unbound bag contents")
            continue
        require(row.get("contentsKnown") is True and count(row.get("slotCount"), 161), "unknown contents")
        require(not bag or positive_id(row.get("containerGuid")), "unbound container")
        for i, slot in indexed(row["slots"], "slot", row["slotCount"]).items():
            gid = slot.get("itemGuid", "0")
            if gid == "0":
                require(not slot.get("entry") and not slot.get("stackCount"), "unbound stack")
                continue
            require(positive_id(gid) and gid not in result and slot.get("metadataKnown") is True
                    and slot.get("bag", 0) == bag and count(slot.get("stackCount")), "unproven stack")
            result[gid] = (bag, i, slot["entry"], slot["stackCount"])
    return result


SUPPLIES = ("drink", "buff_food", "health_restore", "mana_restore", "battle_elixir",
            "guardian_elixir", "flask")


def supplies(inventory, world, minimums):
    """Count exact owned stacks once per supported function. Do not select a consumable."""
    require(isinstance(minimums, dict) and set(minimums) <= set(SUPPLIES)
            and all(count(n) for n in minimums.values()), "invalid supply requirements")
    totals = dict.fromkeys(SUPPLIES, 0)
    carried = {}
    for row in inventory.get("items", []):
        item = row["item"]
        gid = item["itemGuid"]
        require(positive_id(gid) and gid not in carried and row.get("metadataKnown") is True
                and count(item["entry"]) and count(item["stackCount"]), "incomplete owned item facts")
        carried[gid] = (item.get("bag", 0), item.get("slot", 0), item["entry"], item["stackCount"])
        kinds = set()
        info = row.get("consumable") or {}
        for spell in info.get("spells", []):
            if not count(spell.get("spellId")):
                continue
            if info.get("usable") is True:
                if spell.get("drinkSupported") is True and count(spell.get("manaPerTick")):
                    kinds.add("drink")
                if spell.get("foodSupported") is True and count(spell.get("foodAuraSpellId")):
                    kinds.add("buff_food")
            # These are catalog classifications, not evidence of a use or cooldown.
            if spell.get("category") in SUPPLIES[2:]:
                kinds.add(spell["category"])
        for kind in kinds:
            totals[kind] += item["stackCount"]
    require(stacks(inventory) == carried == stacks(world), "owned stack mismatch")
    require(type(inventory.get("manaDrinkCount")) is int
            and inventory["manaDrinkCount"] == totals["drink"], "drink count unknown or inconsistent")
    for kind, minimum in minimums.items():
        require(totals[kind] >= minimum, f"{kind} has {totals[kind]}, requires {minimum}")
    return totals


def inspect_role(role, identity, encounter, inventory, world, need, required):
    sid, guid, visit = identity
    require(isinstance(sid, str) and sid and positive_id(guid) and positive_id(visit), "missing identity")
    require(encounter["sessionId"] == inventory["sessionId"] == sid and
            encounter["selfGuid"] == inventory["selfGuid"] == world["self"]["guid"] == guid and
            encounter["visitId"] == inventory["worldVisitRevision"] == world["visitRevision"] == visit,
            "body or visit changed")
    me = encounter["players"][guid]
    require(me["present"] is True and me["alive"] is True and me["aliveKnown"] is True and
            me["guid"] == guid and me["classKnown"] is True and count(me["classId"]) and me["classId"] == CLASSES[role] and
            world["self"]["present"] is True, "role mismatch")
    require(encounter["hostOwned"] is True and me["combatKnown"] is True
            and me.get("inCombat", False) is False and me["healthKnown"] is True
            and count(me["health"]) and me["health"] == me["maxHealth"], "not ready for the run")
    if role in ("mage", "healer", "warlock"):
        # Public InvokeJSON omits a non-optional uint32 at its default.
        # powerKnown must still be explicit before zero denotes mana.
        kind = me.get("powerType", 0)
        require(me.get("powerKnown") is True and type(kind) is int and kind == 0 and
                count(me.get("maxPower")) and count(me.get("power")) and
                me["maxPower"] * 9 <= me["power"] * 10 <= me["maxPower"] * 10,
                "mana below 90% or unknown")
    require(encounter.get("spellbookKnown") is True, "spellbook not observed")
    require(inventory.get("active", False) is False and inventory.get("closing", False) is False,
            "inventory busy")
    op = inventory.get("operation")
    if op is not None:
        require(op.get("leaseReleased") is True and op.get("status") in
                ("CONFIRMED", "BLOCKED", "SERVER_REJECTED"), "unresolved inventory action")
    for inv_key, world_key in (("inventory", "inventory"), ("equipment", "selfEquipment")):
        rev = inventory[inv_key + "Revision"]
        require(positive_id(rev) and rev == world[world_key + "Revision"] and
                inventory[inv_key + "Known"] is True and world[world_key + "Known"] is True,
                "stale inventory or equipment")
    equip = indexed(inventory["equipment"], "slot", 19)
    actual = indexed(world["selfEquipment"], "slot", 19)
    worn = set()
    for i, slot in equip.items():
        fitted = equipped(slot)
        require(fitted == equipped(actual[i]), f"equipped item mismatch at slot {i}")
        if fitted:
            require(fitted[0] not in worn, "same item in multiple slots")
            worn.add(fitted[0])
    templates = inventory["gearContext"]["templates"]
    main = weapon(equip[15], templates, (13, 17, 21))
    report = dict(mainHand=main["itemId"], ranged=equip[17].get("entry", 0),
                  minimum=need, inventoryRevision=inventory["inventoryRevision"],
                  equipmentRevision=inventory["equipmentRevision"])
    report["supplies"] = supplies(inventory, world, required)
    require(all(row["item"]["itemGuid"] not in worn for row in inventory["items"]),
            "equipped item also in bag")
    if need == 0:
        return report
    bow = weapon(equip[17], templates, (15, 26))
    require(bow["subclass"] in (2, 3, 18) and bow["ammoType"] in (2, 3),
            "projectile weapon unavailable")
    if role == "tank":
        shoot = encounter["spells"]["3018"]
        require(shoot.get("known") is True and shoot.get("metadataKnown") is True, "Shoot not learned")
    require(inventory.get("ammoKnown") is True and world.get("selfAmmoKnown") is True and
            positive_id(inventory.get("ammoRevision")) and inventory["ammoRevision"] == world["selfAmmoRevision"],
            "ammo state unknown or stale")
    selected = inventory.get("ammoEntry", 0)
    require(count(selected) and selected == world.get("selfAmmoEntry"), "ammo not selected")
    ammo = templates[str(selected)]
    require(ammo["available"] is True and ammo["itemId"] == selected and ammo["itemClass"] == 6
            and ammo["subclass"] == bow["ammoType"] and ammo["inventoryType"] == 24, "incompatible projectile")
    remaining = 0
    for row in inventory["items"]:
        if row["item"]["entry"] == selected:
            require(row.get("ammoSelectEligible") is True, "projectile eligibility")
            remaining += row["item"]["stackCount"]
    require(remaining >= need, f"selected ammo {selected} has {remaining}, requires {need}")
    return dict(report, selected=selected, available=remaining, ammoRevision=inventory["ammoRevision"])


def check_party(identities, minimums, read, *, required):
    """Pass bound (sessionId, guid, visitId) tuples and fresh role-specific reads.
    minimums gives ammunition counts. Zero means no projectile shot configured.
    required lists each role’s supply budget, e.g. {"drink": 12} for the healer.
    """
    require(identities.keys() == minimums.keys() == required.keys() == CLASSES.keys(), "five exact roles required")
    require(len({v[1] for v in identities.values()}) == 5 and len({v[0] for v in identities.values()}) == 5,
            "duplicate body or session")
    require(all(type(n) is int and 0 <= n < 2**32 for n in minimums.values()) and minimums["tank"] > 0,
            "provide a positive tank shot budget")
    for role in ("mage", "healer", "warlock"):
        require(isinstance(required[role], dict) and count(required[role].get("drink")),
                f"{role} needs a positive drink budget")
    roster = {v[1] for v in identities.values()}
    issues, reports, groups, maps = [], {}, set(), set()
    for role, identity in identities.items():
        try:
            inv = read(role, "buddy-inventory.state")
            world = read(role, "buddy-world.snapshot")
            actor = read(role, "buddy-actions.encounter_observation")
            group = actor["party"]["group"]
            members = group["members"]
            require(group.get("known") is True and group.get("inGroup") is True
                    and positive_id(group.get("groupGuid")) and group["leaderGuid"] == identities["tank"][1]
                    and len(members) == len(roster)
                    and {m["guid"] for m in members if m.get("online") is True} == roster, "party changed")
            zone = actor["mapId"]
            require(zone == 429 and world["self"].get("mapKnown") is True
                    and world["self"].get("mapId") == zone, "unconfirmed instance map")
            for guid in roster:
                unit = actor["players"][guid]
                require(unit["guid"] == guid and unit["present"] is True and unit["aliveKnown"] is True
                        and unit["alive"] is True and unit.get("mapKnown") is True
                        and unit["mapId"] == zone, "party member missing")
            groups.add(group["groupGuid"])
            maps.add(zone)
            reports[role] = inspect_role(role, identity, actor, inv, world, minimums[role], required[role])
        except ValueError as exc:
            issues.append(f"{role} {exc}")
        except (KeyError, TypeError, AttributeError):
            issues.append(f"{role} missing or malformed observation")
    require(not issues, ", ".join(issues))
    require(len(groups) == len(maps) == 1, "split party or instance map")
    return reports
