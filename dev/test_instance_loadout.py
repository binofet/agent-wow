import copy
import unittest

from instance_loadout import CLASSES, check_party


def loadout():
    team, records = {}, {}
    for i, (role, cls) in enumerate(CLASSES.items(), 1):
        sid, guid, visit = "session-" + str(i), str(i), "3"
        team[role] = sid, guid, visit
        kit = [dict(slot=j,slotKnown=True) for j in range(19)]
        kit[15].update(metadataKnown=True,itemGuid=str(i*100),entry=1000+i,
                       stackCount=1,durabilityKnown=True,durability=37,maxDurability=40)
        bags = [dict(bag=j,slotKnown=True) for j in range(5)]
        bags[0].update(contentsKnown=True,slotCount=16,slots=[dict(slot=k) for k in range(16)])
        inventory = dict(sessionId=sid,selfGuid=guid,worldVisitRevision=visit,
                         equipment=kit,equipmentKnown=True,equipmentRevision="8",
                         inventoryKnown=True,inventoryRevision="12",inventoryBags=bags,
                         gearContext=dict(templates={str(1000+i):dict(available=True,itemId=1000+i,itemClass=2,inventoryType=13)}),items=[])
        actor = dict(selfGuid=guid,sessionId=sid,visitId=visit,hostOwned=True,spellbookKnown=True,
                     spells={},mapId=429,party=dict(group=dict(known=True,inGroup=True,leaderGuid="1",
                     groupGuid="7",members=[dict(guid=str(j),online=True) for j in range(1,6)])),
                     players={str(j):dict(guid=str(j),present=True,alive=True,aliveKnown=True,
                       mapId=429,mapKnown=True,powerType=0,powerKnown=True,power=4500,maxPower=5000,
                       healthKnown=True,health=5000,maxHealth=5000,combatKnown=True,
                       classId=c,classKnown=True) for j,c in enumerate(CLASSES.values(),1)})
        if role in ("tank","rogue"):
            kit[17].update(metadataKnown=True,itemGuid=str(i*100+10),entry=19560,
                           stackCount=1,durabilityKnown=True,durability=54,maxDurability=75)
        if role=="tank":
            actor["spells"]["3018"]=dict(known=True,metadataKnown=True)
            inventory.update(ammoKnown=True,ammoRevision="4",ammoEntry=11285)
            inventory["gearContext"]["templates"].update({
                "19560":dict(available=True,itemId=19560,itemClass=2,subclass=2,ammoType=2,inventoryType=15),
                "11285":dict(available=True,itemId=11285,itemClass=6,subclass=2,inventoryType=24)})
            for j in (3,9):
                item=dict(bag=0,slot=j,entry=11285,itemGuid=str(10000+j),stackCount=500)
                inventory["items"].append(dict(item=item,metadataKnown=True,ammoSelectEligible=True))
                bags[0]["slots"][j]=dict(item,metadataKnown=True)
        inventory["manaDrinkCount"] = 0
        if role in ("mage", "healer", "warlock"):
            item = dict(bag=0, slot=5, entry=8079, itemGuid=str(20000+i), stackCount=12)
            drink = dict(usable=True, spells=[dict(drinkSupported=True, spellId=22734, manaPerTick=420)])
            inventory["items"].append(dict(item=item, metadataKnown=True, consumable=drink))
            inventory["manaDrinkCount"] = 12
            bags[0]["slots"][5] = dict(item, metadataKnown=True)
        world=dict(self=dict(guid=guid,present=True,mapKnown=True,mapId=429),visitRevision=visit,
                   inventoryKnown=True,inventoryRevision="12",inventoryBags=copy.deepcopy(bags),
                   selfEquipment=copy.deepcopy(kit),selfEquipmentKnown=True,selfEquipmentRevision="8",
                   selfAmmoKnown=True,selfAmmoEntry=11285,selfAmmoRevision="4")
        records[role]={"buddy-actions.encounter_observation":actor,
                       "buddy-inventory.state":inventory,"buddy-world.snapshot":world}
    return team, records


class WestTest(unittest.TestCase):
    def setUp(self):
        self.ids,self.data=loadout()
        self.budget=dict.fromkeys(self.ids,0)
        self.budget["tank"]=1000
        self.needs = {role: {"drink": 10} if role in ("mage", "healer", "warlock") else {} for role in self.ids}

    def probe(self):
        def read(role,method):
            return self.data[role][method]
        return check_party(self.ids,self.budget,read,required=self.needs)

    def test_all_roles(self):
        before=copy.deepcopy(self.data)
        out=self.probe()
        self.assertEqual(set(out),set(CLASSES))
        self.assertEqual(out["tank"]["available"],1000)
        self.assertEqual(out["rogue"]["minimum"],0)
        self.assertEqual(before,self.data)
        self.budget["rogue"]=50
        with self.assertRaisesRegex(ValueError,"rogue"):
            self.probe()

    def test_exact_equipment_every_role(self):
        for role in CLASSES:
            for field,new in (("durability",0),("metadataKnown",False),("itemGuid","0")):
                with self.subTest(role=role,field=field):
                    self.setUp()
                    self.data[role]["buddy-inventory.state"]["equipment"][15][field]=new
                    with self.assertRaisesRegex(ValueError,role):
                        self.probe()

    def test_unproven_ammo(self):
        for field,new in (("inventoryKnown",False),("ammoKnown", False),("ammoRevision","2"),
                          ("ammoEntry",0),("ammoEntry",999),("worldVisitRevision","5"),
                          ("equipmentRevision","9"),("sessionId","other"),("selfGuid","99"),
                          ("items",[]),("active",True),("operation",dict(status="UNKNOWN"))):
            with self.subTest(field=field):
                self.setUp()
                self.data["tank"]["buddy-inventory.state"][field]=new
                with self.assertRaisesRegex(ValueError,"tank"):
                    self.probe()

    def test_exact_stacks(self):
        for reason in ("stack","unknown","duplicate","broken","bullets","budget","spell","missing","noSelection"):
            with self.subTest(reason=reason):
                self.setUp()
                t=self.data["tank"]
                v=t["buddy-inventory.state"]
                w=t["buddy-world.snapshot"]
                if reason=="stack":w["inventoryBags"][0]["slots"][3]["stackCount"]=0
                if reason=="unknown":v["items"][0]["ammoSelectEligible"]=False
                if reason=="duplicate":v["items"][1]=v["items"][0]
                if reason=="broken":w["selfEquipment"][17]["durability"]=0
                if reason=="bullets":v["gearContext"]["templates"]["11285"]["subclass"]=3
                if reason=="budget":self.budget["tank"]=1001
                if reason=="spell":t["buddy-actions.encounter_observation"]["spells"]={}
                if reason=="missing":v["inventoryBags"][0]["contentsKnown"]=False
                if reason=="noSelection":v["ammoEntry"]=w["selfAmmoEntry"]=0
                with self.assertRaisesRegex(ValueError,"tank"):
                    self.probe()


    def test_all_supplies(self):
        for case in ("over_budget", "unknown", "world", "unsupported", "unknown_count",
                     "not_usable", "potion", "duplicated", "unconfigured", "bad_map"):
            with self.subTest(case=case):
                self.setUp()
                row = self.data["healer"]
                inv = row["buddy-inventory.state"]
                water = inv["items"][0]
                if case == "over_budget":
                    self.needs["healer"]["drink"] = 13
                if case == "unknown":
                    water["metadataKnown"] = False
                if case == "world":
                    row["buddy-world.snapshot"]["inventoryBags"][0]["slots"][5]["stackCount"] = 10
                if case == "unsupported":
                    water["consumable"]["spells"][0]["drinkSupported"] = False
                if case == "unknown_count":
                    inv.pop("manaDrinkCount")
                if case == "not_usable":
                    water["consumable"]["usable"] = False
                if case == "potion":
                    self.needs["healer"]["mana_restore"] = 1
                if case == "duplicated":
                    self.needs["healer"]["drink"] = 20
                    water["consumable"]["spells"] *= 2
                if case == "unconfigured":
                    self.needs["healer"] = {}
                if case == "bad_map":
                    row["buddy-actions.encounter_observation"]["mapId"] = 1
                with self.assertRaisesRegex(ValueError, "healer"):
                    self.probe()

    def test_all_equipped_items(self):
        for case in ("nondurable", "incomplete", "broken", "impossible", "different_max", "armor"):
            with self.subTest(case=case):
                self.setUp()
                row = self.data["tank"]
                inv = row["buddy-inventory.state"]
                world = row["buddy-world.snapshot"]
                for slot in (inv["equipment"][5], world["selfEquipment"][5]):
                    slot.update(itemGuid="999", entry=99, metadataKnown=True, stackCount=1,
                                durabilityKnown=True, durability=0, maxDurability=0)
                    if case == "incomplete":
                        slot.update(metadataKnown=False, durabilityKnown=False)
                    if case == "broken":
                        slot.update(maxDurability=8)
                    if case == "impossible":
                        slot.update(durability=8, maxDurability=1)
                if case == "different_max":
                    world["selfEquipment"][15]["maxDurability"] = 41
                if case == "armor":
                    inv["gearContext"]["templates"]["1001"]["itemClass"] = 4
                if case == "nondurable":
                    self.probe()
                else:
                    with self.assertRaisesRegex(ValueError, "tank"):
                        self.probe()

    def test_public_mana_projection(self):
        # A non-optional zero enum/uint32 is absent in public proto JSON.
        for role in ("healer", "mage", "warlock"):
            enc = self.data[role]["buddy-actions.encounter_observation"]
            enc["players"][enc["selfGuid"]].pop("powerType")
        self.assertEqual(set(self.probe()), set(CLASSES))
        enc["players"][enc["selfGuid"]]["powerKnown"] = False
        with self.assertRaisesRegex(ValueError, "warlock"):
            self.probe()

    def test_mana_ready(self):
        for role in ("healer", "mage", "warlock"):
            for change in ({"power": 4499}, {"powerType": 1}, {"powerType": None}, {"powerType": False}, {"powerKnown": False}):
                with self.subTest(role=role, change=change):
                    self.setUp()
                    own = self.data[role]["buddy-actions.encounter_observation"]
                    own["players"][own["selfGuid"]].update(change)
                    with self.assertRaisesRegex(ValueError, role):
                        self.probe()

    def test_mana_potion_count(self):
        row = self.data["mage"]
        inv = row["buddy-inventory.state"]
        self.needs["mage"]["mana_restore"] = 2
        item = dict(bag=0, slot=6, entry=13444, itemGuid="999", stackCount=2)
        spell = dict(category="mana_restore", spellId=17531)
        inv["items"].append(dict(item=item, metadataKnown=True, consumable=dict(spells=[spell, spell])))
        for view in [inv, row["buddy-world.snapshot"]]:
            view["inventoryBags"][0]["slots"][6] = dict(item, metadataKnown=True)
        self.assertEqual(self.probe()["mage"]["supplies"]["mana_restore"], 2)

    def test_scope_and_quiet(self):
        for case in ("busy", "healer_missing", "foreign", "class", "leader", "empty_op",
                     "split", "not_owned", "health", "offline", "spellbook"):
            with self.subTest(case=case):
                self.setUp()
                tank = self.data["tank"]
                actor = tank["buddy-actions.encounter_observation"]
                me = actor["players"]["1"]
                group = actor["party"]["group"]
                if case == "busy":
                    me["inCombat"] = True
                if case == "healer_missing":
                    del actor["players"]["2"]
                if case == "foreign":
                    group["members"][2]["guid"] = "88"
                if case == "class":
                    me["classId"] = True
                if case == "leader":
                    group["leaderGuid"] = "2"
                if case == "empty_op":
                    tank["buddy-inventory.state"]["operation"] = {}
                if case == "split":
                    group["groupGuid"] = "8"
                if case == "not_owned":
                    actor["hostOwned"] = False
                if case == "health":
                    me["health"] = 0
                if case == "offline":
                    group["members"][2]["online"] = False
                if case == "spellbook":
                    actor["spellbookKnown"] = False
                with self.assertRaises(ValueError):
                    self.probe()


if __name__=="__main__":
    unittest.main()
