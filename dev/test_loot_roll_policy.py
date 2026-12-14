"""Run the shared roll policy in the real bounded Lua evaluator, offline."""
import copy
import importlib.machinery
import importlib.util
import os
from pathlib import Path
import subprocess
import sys
import unittest
from unittest.mock import patch

from class_policy import bundle_source as class_bundle_source
from test_gear_check import tuned_class_source

ROOT = Path(__file__).resolve().parent.parent
loader = importlib.machinery.SourceFileLoader('roll_policy_host', str(ROOT/'dev/task-runtime'))
spec = importlib.util.spec_from_loader(loader.name, loader)
host = importlib.util.module_from_spec(spec)
loader.exec_module(host)
GUID = str(0x4000000000009871)


def armor(entry=5000, **fields):
    return dict(dict(itemId=entry, available=True, itemClass=4, subclass=1, inventoryType=20,
        quality=2, armorComparisonKnown=True, armor=10, itemLevel=10, requiredLevel=10,
        allowableClass=0xffffffff, allowableRace=0xffffffff, stats=[dict(type=5, value=2)]), **fields)


def weapon(entry=6000, **fields):
    return dict(dict(itemId=entry, available=True, itemClass=2, subclass=15, inventoryType=13,
        quality=2, armorComparisonKnown=True, weaponComparisonKnown=True, itemLevel=10, requiredLevel=10, armor=0,
        allowableClass=0xffffffff, allowableRace=0xffffffff, delayMs=2000,
        damages=[dict(minimum=8, maximum=12)], stats=[]), **fields)


class LootRollPolicyTests(unittest.TestCase):
    @staticmethod
    def compose(gear, finalize="policy.commit(result.action)", *, classes=None):
        code = (ROOT/'behaviors/loot-roll.lua').read_text()
        if classes is None:
            classes = class_bundle_source(ROOT/'behaviors')
        return classes+'local gear=(function()\n'+gear+'\nend)()\nlocal policy=(function()\n'+code+'\nend)()\n'+"""
return {decide=function(frame)
    if frame.checkpoint then assert(policy.import_state(frame.checkpoint)) end
    for _,event in ipairs(frame.events or {}) do assert(policy.on_event(event)) end
    local result=policy.decide(frame,gear)
"""+finalize+"""
    return {decision=result,checkpoint=policy.export_state()}
end}
"""

    @classmethod
    def setUpClass(cls):
        binary = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
        if not binary or not Path(binary).is_file() or not os.access(binary, os.X_OK):
            raise RuntimeError('build cmd/luapolicy and set BUDDY_LUAPOLICY_TEST_BINARY to its executable')
        # Roll decisions execute inside the accepted encounter session.
        cls.bridge = host.Bridge(binary, ROOT/'modules', execution_profile='session')
        cls.gear_source = (ROOT/'behaviors/gear.lua').read_text()
        cls.source = cls.compose(cls.gear_source)

    def setUp(self):
        self.checkpoint = None
        self.sequence = 0
        self.view = dict(sessionId='aw-roll-test', selfGuid='4', visitId='3', revision='1',
            player=dict(guid='4', present=True, mapKnown=True, classKnown=True, classId=8,
                raceKnown=True, raceId=1, levelKnown=True, level=10),
            skillsKnown=True, skillsComplete=True, skillsRevision='1',
            skills=[dict(skillId=415, value=75, maxValue=75)],
            equipmentKnown=True, equipmentRevision='1', equipment=[dict(slot=i, slotKnown=True) for i in range(19)],
            metadata=[armor()], offers=[self.offer()])

    @staticmethod
    def offer(**fields):
        return dict(dict(rollGuid=GUID, revision='1', visitId='3', mapId=0, lootSlot=2,
            itemEntry=5000, itemCount=1, offeredMask=15, remainingMs='60000',
            available=True, phase='pending'), **fields)

    def tick(self, view=None, new_event=True, **frame_fields):
        events = []
        if new_event:
            self.sequence += 1
            events = [dict(kind='loot_roll_observation', sequence=str(self.sequence),
                value=copy.deepcopy(self.view if view is None else view))]
        frame = dict(session_id='aw-roll-test', input=dict(kind='loot_roll', observationSequence=str(self.sequence)),
            events=events, **frame_fields)
        if self.checkpoint is not None:
            frame['checkpoint'] = self.checkpoint
        result = self.bridge.evaluate(self.source, frame)
        self.checkpoint = result['checkpoint']
        return result['decision']

    def choice(self, expected):
        action = self.tick()['action']
        self.assertEqual(action, dict(capability='loot_roll', sessionId='aw-roll-test', selfGuid='4',
            visitId='3', rollGuid=GUID, offerRevision='1', choice=expected, lootSlot=2,
            mapId=0, itemEntry=5000, randomSuffix=0, randomProperty=0, count=1,
            offeredMask=self.view['offers'][0]['offeredMask']))
        return action

    def equip(self, slot=4, entry=5001):
        self.view['equipment'][slot].update(itemGuid='4611686018427387905', entry=entry,
            stackCount=1, metadataKnown=True, enhancementsKnown=True, durabilityKnown=True,
            durability=30, maxDurability=30)

    def assert_wait_then_fallback(self, expected="pass"):
        self.assertNotIn('action', self.tick())
        self.view['offers'][0]['remainingMs'] = '1500'
        self.assertEqual(self.tick()['action']['choice'], expected)

    def test_component_bridge_matches_the_native_session_profile(self):
        # Force the one-shot fallback so the session profile is observed on a real
        # luapolicy argv; the persistent server carries the same profile (see
        # test_task_runtime.py) but this test pins the host's profile selection.
        with patch.object(host, '_server_for',
                    side_effect=host._PolicyServerDead('fork-profile coverage')), \
                patch.object(host.subprocess, 'run', wraps=host.subprocess.run) as calls:
            self.choice('need')
        self.assertEqual(calls.call_count, 1)
        command = calls.call_args.args[0]
        self.assertEqual(command[command.index('--execution-profile')+1], 'session')
        self.assertNotIn('--execution-ms', command)
        self.assertNotIn('--value-bytes', command)

    def test_current_full_bundle_preserves_roll_winner_checkpoint_and_pure_exports(self):
        bundle = subprocess.check_output(
            [sys.executable, '-B', str(ROOT / 'dev/encounter-bundle')], text=True)
        source = 'local policy=(function()\n'+bundle+'\nend)()\n'+'''
return {decide=function(input)
    assert(type(policy.starter_spell)=="function")
    assert(type(policy.profession_practice_choice)=="function")
    local frame={session_id=input.session_id,cursor=input.sequence,pending=input.pending or {},
        input={kind="loot_roll",observationSequence=input.sequence,
            observationSequences={loot_roll=input.sequence}},clock={monotonicMs=1}}
    if input.checkpoint then assert(policy.import_state(input.checkpoint)) end
    assert(policy.on_event({kind="loot_roll_observation",sequence=input.sequence,value=input.view}))
    local decision=policy.decide(frame)
    local checkpoint=policy.export_state()
    checkpoint.session_id=frame.session_id;checkpoint.cursor=frame.cursor;checkpoint.pending=frame.pending
    local practice=policy.profession_practice_choice({mode="choose",sessionId=frame.session_id,selfGuid="4",
        professionState={sessionId=frame.session_id,selfGuid="4",revision="1",skillsRevision="1",
            inventoryRevision="1",backpackRevision="0",skillsKnown=true,spellsKnown=true,inventoryKnown=true,
            skills={{skillId=129,rank=1,maximum=75}},
            recipes={{skillId=129,spellId=3275,known=true,ready=true,requirementsVerified=true}}},
        requestedSkills={129},attempts={}})
    return {decision=decision,checkpoint=checkpoint,practice=practice,
        starter=policy.starter_spell({selection="cave_cohort"})}
end}
'''
        # This is the maintained whole accepted-source query profile. It is
        # not a full-bundle/default5ms or native/live performance assertion.
        bridge = host.Bridge(self.bridge.binary, ROOT / 'modules', execution_ms=1000)
        checkpoint, sequence = None, 0

        def step(view, pending=None):
            nonlocal checkpoint, sequence
            sequence += 1
            frame = dict(session_id='aw-roll-test', sequence=str(sequence),
                         view=copy.deepcopy(view), pending=pending or [])
            if checkpoint is not None:
                frame['checkpoint'] = checkpoint
            result = bridge.evaluate(source, frame)
            checkpoint = result['checkpoint']
            self.assertEqual(result['practice'], {'status': 'selected', 'skillId': 129, 'spellId': 3275})
            self.assertEqual(result['starter'], {'status': 'invalid'})
            return result['decision']

        first = step(self.view)
        self.assertEqual(first['action']['capability'], 'loot_roll')
        self.assertEqual(first['action']['choice'], 'need')
        self.assertEqual(first['action']['rollGuid'], GUID)
        key = '3:'+GUID+':1'
        self.assertEqual(checkpoint['data']['lootRoll']['data']['reservations'], {key: 'need'})
        for phase, available, remaining in (('pending', True, '60000'),
                                            ('voted', False, '60000'), ('expired', False, '0')):
            view = copy.deepcopy(self.view)
            view['offers'][0].update(phase=phase, available=available, remainingMs=remaining)
            self.assertNotIn('action', step(view))
            self.assertEqual(checkpoint['data']['lootRoll']['data']['reservations'], {key: 'need'})
        view = copy.deepcopy(self.view)
        view['offers'] = [self.offer(rollGuid=str(int(GUID)+1), remainingMs='0')]
        self.assertNotIn('action', step(view))
        view['offers'][0]['remainingMs'] = '60000'
        self.assertNotIn('action', step(view, [{'action_id': 'prior-owned-action'}]))
        self.assertEqual(checkpoint['data']['lootRoll']['data']['reservations'], {key: 'need'})

    def test_default_encounter_votes_once_during_confirmed_water_rest(self):
        bundle = subprocess.check_output([sys.executable, '-B', str(ROOT/'dev/encounter-bundle')], text=True)
        source = 'local p=(function()\n' + bundle + '\nend)()\n' + '''
return {decide=function(input)
    local f=input.frame
    if input.saved then assert(p.import_state(input.saved)) end
    for _,e in ipairs(input.events) do assert(p.on_event(e)) end
    local decision=p.decide(f)
    local saved=p.export_state()
    saved.session_id=f.session_id;saved.cursor=f.cursor;saved.pending=f.pending
    return {decision=decision,saved=saved}
end}
'''
        bridge = host.Bridge(self.bridge.binary, ROOT/'modules', execution_ms=1000)
        sid, self_guid = self.view['sessionId'], self.view['selfGuid']
        unit = dict(present=True, alive=True, aliveKnown=True, powerKnown=True, powerType=0, power=30, maxPower=100)
        nav = dict(movementOwner={})
        obs = dict(sessionId=sid, selfGuid=self_guid, visitId='3', mapId=0, players={self_guid: unit}, navigation=nav)
        auras = dict(complete=True, targetGuid=self_guid, revision='1', auras=[])
        water = dict(metadataKnown=True, item=dict(itemGuid='4611686018427387905', entry=3772, stackCount=5),
                     consumable=dict(usable=True, spells=[dict(spellId=1133, drinkSupported=True, manaPerTick=41)]))
        inventory = dict(sessionId=sid, selfGuid=self_guid, inventoryKnown=True, inventoryRevision='1',
                         items=[water], consumableContext=dict(bodyReady=True, selfAuras=auras))
        saved, sequence = None, 0

        def step(offers=(), receipt=None):
            nonlocal saved, sequence
            events, sequences = [], {}
            if receipt:
                events.append(dict(kind='action_receipt', receipt=receipt))
            for phase, view in [('inventory', inventory), ('loot_roll', dict(self.view, offers=list(offers))), ('encounter', obs)]:
                sequence += 1
                sequences[phase] = str(sequence)
                events.append(dict(kind=phase+'_observation', sequence=str(sequence), value=view))
            frame = dict(session_id=sid, cursor=str(sequence), pending=[], clock=dict(monotonicMs=sequence),
                         input=dict(kind='encounter', observationSequence=sequences['encounter'], observationSequences=sequences))
            result = bridge.evaluate(source, dict(saved=saved, events=events, frame=frame))
            saved = result['saved']
            return result['decision']

        acquire = step()['action']
        self.assertEqual((acquire['capability'], acquire['mode']), ('movement_owner', 'acquire'))
        nav['movementOwner'] = dict(active=True, owner=acquire['owner'], remainingMs=1900)
        use = step(receipt=dict(outcome='confirmed', payload=dict(acquire, result=dict(token='7'))))['action']
        self.assertEqual((use['capability'], use['spellId']), ('consume', 1133))
        water['item']['stackCount'] -= 1
        auras.update(revision='2', auras=[dict(spellId=1133, positive=True, casterGuid=self_guid)])
        inventory['lastConsumableUse'] = dict(requestId=use['requestId'], inventoryConfirmed=True, auraObserved=True)
        rest = step(receipt=dict(outcome='settled_unverified', payload=use))
        self.assertTrue(rest['consumable']['hold'])
        self.assertNotIn('action', rest)
        vote = step([self.offer()])
        self.assertTrue(vote['consumable']['hold'])
        self.assertNotIn('followFormation', vote)
        self.assertEqual((vote['action']['capability'], vote['action']['choice'], vote['action']['rollGuid']),
                         ('loot_roll', 'need', GUID))
        repeated = step([self.offer()])
        self.assertTrue(repeated['consumable']['hold'])
        self.assertNotIn('action', repeated)

    def test_empty_supported_slot_needs_and_proposal_preserves_exact_offer(self):
        self.choice('need')

    def test_equal_or_dominated_armor_disenchants_without_enchanting_skill(self):
        for current_armor in (10, 20):
            with self.subTest(current_armor=current_armor):
                self.setUp()
                self.equip()
                self.view['metadata'].append(armor(5001, armor=current_armor))
                self.assertNotIn(333, [s['skillId'] for s in self.view['skills']])
                self.choice('disenchant')

    def test_only_assigned_mira_body_disenchants_other_bodies_pass(self):
        for actor, expected in (('4', 'disenchant'), ('5', 'pass'), ('11', 'pass')):
            with self.subTest(actor=actor):
                self.setUp()
                self.view['selfGuid'] = actor
                self.view['player']['guid'] = actor
                self.equip()
                self.view['metadata'].append(armor(5001, armor=20))
                action = self.tick()['action']
                self.assertEqual((action['selfGuid'], action['choice']), (actor, expected))
        self.setUp()
        self.view['selfGuid'] = self.view['player']['guid'] = '11'
        self.assertEqual(self.tick()['action']['choice'], 'need')

    def test_mira_does_not_invent_an_unoffered_disenchant_choice(self):
        self.equip()
        self.view['metadata'].append(armor(5001, armor=20))
        self.view['offers'][0]['offeredMask'] = 3
        self.assertEqual(self.tick()['action']['choice'], 'pass')

    def test_known_non_need_role_choices_cover_every_mask_without_greed(self):
        for actor in ('4','5','11'):
            for useful in (True,False):
                for mask in range(16):
                    with self.subTest(actor=actor,useful=useful,mask=mask):
                        self.setUp();self.view['selfGuid']=self.view['player']['guid']=actor
                        if not useful:
                            self.equip();self.view['metadata'].append(armor(5001,armor=20))
                        self.view['offers'][0]['offeredMask']=mask
                        expected=('need' if useful and mask&2 else 'disenchant' if not useful and actor=='4' and mask&8 else 'pass' if mask&1 else None)
                        action=self.tick().get('action')
                        self.assertEqual(action and action['choice'],expected)
                        if action:self.assertEqual(action['offeredMask'],mask)

    def test_unknown_facts_wait_then_offered_role_choice_at_exact_deadline(self):
        for actor in ('4','5','11'):
            for mask in range(16):
                with self.subTest(actor=actor,mask=mask):
                    self.setUp();self.view['selfGuid']=self.view['player']['guid']=actor
                    self.view['metadata']=[]
                    self.view['offers'][0].update(offeredMask=mask,remainingMs='1501')
                    self.assertNotIn('action',self.tick())
                    self.view['offers'][0]['remainingMs']='1500'
                    expected='pass' if mask&1 else None
                    action=self.tick().get('action')
                    self.assertEqual(action and action['choice'],expected)
                    self.view['offers']=[self.offer(rollGuid=str(int(GUID)+1),offeredMask=mask,remainingMs='0')]
                    self.assertNotIn('action',self.tick())

    def test_historical_greed_and_other_reserved_votes_survive_import_without_revote(self):
        for reserved in ('pass','need','disenchant','greed'):
            with self.subTest(reserved=reserved):
                self.setUp()
                self.checkpoint=dict(version=1,data=dict(sessionId='aw-roll-test',selfGuid='4',
                    reservations={'3:'+GUID+':1':reserved}))
                self.assertNotIn('action',self.tick())
                self.assertEqual(self.checkpoint['data']['reservations']['3:'+GUID+':1'],reserved)

    def test_same_shared_scorer_edit_changes_next_offer_without_replaying_reserved_vote(self):
        self.equip()
        self.view['metadata'][0]['stats'] = [dict(type=5, value=3)]
        self.view['metadata'].append(armor(5001, armor=45))
        self.choice('disenchant')
        classes = tuned_class_source('mage', '{armorWeight=1,statWeights={[5]=40}}')
        self.source = self.compose(self.gear_source, classes=classes)
        self.assertNotIn('action', self.tick())
        self.view['offers'] = [self.offer(rollGuid=str(int(GUID)+1), revision='2')]
        self.assertEqual(self.tick()['action']['choice'], 'need')

    def test_actual_preview_receives_no_fabricated_candidate_guid(self):
        actual = 'local gear=(function()\n'+self.gear_source+'\nend)()\n'+"""
local appraise=gear.appraise
gear.appraise=function(frame)
    assert(frame.candidateFacts.itemGuid==nil and frame.candidateFacts.enhancementsKnown==nil)
    assert(frame.view.equipment[5].itemGuid=='4611686018427387905')
    return appraise(frame)
end
return gear
"""
        self.source = self.compose(actual)
        self.equip()
        self.view['metadata'].append(armor(5001, armor=5))
        self.choice('need')

    def test_missing_shared_preview_cannot_fall_back_to_local_comparison(self):
        self.source = self.compose('return {}')
        self.assert_wait_then_fallback()

    def test_sparse_metadata_ids_use_same_bounded_policy(self):
        for entry in (99000, 2147483647):
            with self.subTest(entry=entry):
                self.setUp()
                self.view['metadata'] = [armor(entry)]
                self.view['offers'][0]['itemEntry'] = entry
                self.assertEqual(self.tick()['action']['choice'], 'need')

    def test_shared_armor_upgrade_needs_and_unprofiled_tradeoff_is_not_an_upgrade(self):
        self.equip()
        self.view['metadata'].append(armor(5001, armor=5, stats=[dict(type=5, value=1)]))
        self.choice('need')
        self.setUp()
        self.equip()
        self.view['metadata'].append(armor(5001, armor=5, stats=[dict(type=5, value=3)]))
        self.choice('disenchant')

    def test_future_level_allowance_is_lua_and_permanent_mask_exclusion_is_non_useful(self):
        for required, expected in ((11, 'need'), (12, 'need'), (13, 'need'), (14, 'disenchant')):
            with self.subTest(required=required):
                self.setUp()
                self.view['metadata'][0]['requiredLevel'] = required
                self.choice(expected)
        self.setUp()
        self.view['metadata'][0]['allowableClass'] = 1
        self.choice('disenchant')

    def test_future_need_requires_every_other_placement_check(self):
        for level_only in (None, False, True):
            with self.subTest(level_only=level_only):
                self.setUp()
                self.view['metadata'][0]['requiredLevel']=11
                placement=dict(equipmentSlot=4,blockedReason='item_required_level_not_met',
                               proficiencyKnown=True,requiredProficiency=415,observedProficiency=75)
                if level_only is not None:
                    placement['levelOnlyBlocker']=level_only
                self.view['gearPlacements']={'5000':dict(placements=[placement])}
                if level_only:
                    self.choice('need')
                else:
                    self.assert_wait_then_fallback()

    def test_future_bag_need_uses_its_own_level_proof_and_inventory_revision(self):
        for proof, revision in ((True,'5'), (False,'5'), (True,None)):
            with self.subTest(proof=proof, revision=revision):
                self.setUp()
                bag=self.view['metadata'][0]
                bag.update(itemClass=1,subclass=0,inventoryType=18,requiredLevel=11,containerSlots=14,stats=[],armor=0)
                self.view['gearTemplates']={'5000':dict(bag,resistances=[0]*6)}
                self.view['inventoryKnown']=True
                self.view['inventoryRevision']=revision
                self.view['inventoryBags']=[dict(bag=1,slotKnown=True,contentsKnown=True)]
                self.view['gearPlacements']={'5000':dict(placements=[dict(equipmentSlot=19,
                    blockedReason='bag_required_level_not_met',proficiencyKnown=True,levelOnlyBlocker=proof)])}
                if proof and revision:
                    self.choice('need')
                else:
                    self.assert_wait_then_fallback()

    def test_unknown_identity_proficiency_equipment_or_metadata_waits_then_role_fallback(self):
        for fault in ('class', 'race', 'level', 'skills', 'incomplete_skills', 'equipment', 'missing', 'omitted', 'special'):
            with self.subTest(fault=fault):
                self.setUp()
                if fault in ('class', 'race', 'level'):
                    self.view['player'][fault+'Known'] = False
                elif fault == 'skills':
                    self.view['skillsKnown'] = False
                elif fault == 'incomplete_skills':
                    self.view['skillsComplete'] = False
                elif fault == 'equipment':
                    self.view['equipmentKnown'] = False
                elif fault == 'missing':
                    self.view['metadata'] = []
                elif fault == 'omitted':
                    self.view.pop('metadata')
                else:
                    self.view['metadata'][0]['armorComparisonKnown'] = False
                self.assert_wait_then_fallback()

    def test_equipped_enhancements_and_random_offer_properties_are_unknown(self):
        for fault in ('enhanced', 'unknown_enhancements', 'suffix', 'property'):
            with self.subTest(fault=fault):
                self.setUp()
                self.equip()
                self.view['metadata'].append(armor(5001, armor=1))
                if fault == 'enhanced':
                    self.view['equipment'][4]['hasEnhancements'] = True
                elif fault == 'unknown_enhancements':
                    self.view['equipment'][4]['enhancementsKnown'] = False
                else:
                    self.view['offers'][0]['randomSuffix' if fault == 'suffix' else 'randomProperty'] = 1
                self.assert_wait_then_fallback()

    def test_weapon_needs_only_full_comparison_current_proficiency_and_dps_upgrade(self):
        self.view['metadata'] = [weapon(), weapon(6001, damages=[dict(minimum=2, maximum=4)])]
        self.view['offers'][0]['itemEntry'] = 6000
        self.view['skills'].append(dict(skillId=173, value=50, maxValue=75))
        self.equip(15, 6001)
        self.assertEqual(self.tick()['action']['choice'], 'need')
        self.setUp()
        self.view['metadata'] = [weapon(weaponComparisonKnown=False)]
        self.view['offers'][0]['itemEntry'] = 6000
        self.assert_wait_then_fallback()

    def wand_observation(self):
        # The comparison has the same damage, listed stats and passive effect
        # as the two queried wands. The source GUIDs and entries are synthetic.
        old = weapon(6001, subclass=19, inventoryType=26, delayMs=1600,
                     damages=[dict(minimum=44, maximum=82, school=2), {}],
                     stats=[dict(type=5, value=6), dict(type=6, value=3)])
        new = weapon(6000, subclass=19, inventoryType=26, delayMs=1600,
                     damages=[dict(minimum=65, maximum=122, school=6), {}], hasSpell=True)
        self.view['metadata'] = [dict(x, weaponComparisonKnown=False, armorComparisonKnown=False) for x in (old, new)]
        for item in (old, new):
            item.update(itemSpellsKnown=True, itemSpells=[dict(slot=i) for i in range(5)],
                        rangeModifier=100.0, resistances=[0]*6)
        effect = dict(kind=6, points=13, dice=1, miscValue=126, targetA=1)
        new['itemSpells'][0].update(spellId=9342, trigger=1, cooldownMs=-1, categoryCooldownMs=-1,
            clientDefinitionKnown=True, clientBuild=12340, durationIndex=21, attributes=[192]+[0]*7,
            conditions=[0]*8, effects=[dict(effect, aura=13), dict(effect, aura=135)])
        self.view['gearTemplates'] = {str(row['itemId']):row for row in (old,new)}
        self.view['player']['classId'] = 9
        self.view['skills'] = [dict(skillId=228, value=50, maxValue=75)]
        self.view['offers'][0]['itemEntry'] = new['itemId']
        self.equip(17, old['itemId'])
        return old,new

    def test_wand_roll_values_queried_passive_at_role_weights(self):
        self.wand_observation()
        classes = tuned_class_source('warlock', '{statWeights={[5]=.8,[6]=.5,[45]=1.4},rangedDpsWeight=0}')
        self.source = self.compose(self.gear_source, classes=classes)
        decision = self.tick()
        self.assertEqual((decision.get('action') or {}).get('choice'), 'need')
        self.assertAlmostEqual(decision['assessment']['comparison']['scoreGain'], 11.9)
        self.assertNotIn('action', self.tick())

    def test_stock_caster_roles_value_wand_upgrades(self):
        for class_id in (5, 8, 9):
            with self.subTest(class_id=class_id):
                self.setUp()
                self.wand_observation()
                self.view['player']['classId'] = class_id
                decision = self.tick()
                self.assertEqual(decision['action']['choice'], 'need')
                self.assertAlmostEqual(decision['assessment']['comparison']['scoreGain'], 51.0625)

    def test_role_appraisal_is_independent_of_gear_category(self):
        cases = [(2, 7, 21, 15, 43), (2, 2, 15, 17, 45), (4, 0, 2, 1, 0),
                 (4, 0, 11, 11, 0), (4, 0, 12, 13, 0), (4, 0, 23, 16, 0),
                 (4, 6, 14, 16, 433), (4, 0, 28, 17, 0), (4, 1, 4, 3, 415),
                 (4, 0, 19, 18, 0)]
        for kind, subclass, invtype, slot, skill in cases:
            with self.subTest(invtype=invtype):
                self.setUp()
                old, new = self.wand_observation()
                for item in (old, new, *self.view['metadata']):
                    item.update(itemClass=kind, subclass=subclass, inventoryType=invtype,
                                comparisonPropertiesKnown=True, rangeModifier=0)
                    if kind != 2:
                        item.update(delayMs=0, damages=[])
                if invtype in (14, 15):
                    self.view['player']['classId'] = 2 if invtype == 14 else 3
                    old['stats'] = []
                    self.view['metadata'][0]['stats'] = []
                self.view['skills'] = [dict(skillId=skill, value=50, maxValue=75)] if skill else []
                self.view['equipment'][17] = dict(slot=17, slotKnown=True)
                self.equip(slot, old['itemId'])
                occupied = self.view['equipment'][slot]
                self.view['gearPlacements'] = {str(new['itemId']):dict(placements=[dict(
                    equipmentSlot=slot, incumbentItemGuid=occupied['itemGuid'], incumbentEntry=old['itemId'],
                    mechanicalExecutable=True, proficiencyKnown=True, requiredProficiency=skill,
                    observedProficiency=50 if skill else 0, displaced=[dict(equipmentSlot=slot,
                        itemGuid=occupied['itemGuid'], entry=old['itemId'])])])}
                decision = self.tick()
                self.assertEqual((decision.get('action') or {}).get('choice'), 'need')
                self.assertEqual(decision['assessment']['comparison']['spellPowerGain'], 13)

    def test_legendary_ring_prices_both_actual_slots(self):
        old, new = self.wand_observation()
        for item in (old, new, *self.view['metadata']):
            item.update(itemClass=4, subclass=0, inventoryType=11, quality=5,
                        delayMs=0, damages=[], comparisonPropertiesKnown=True)
        strong = dict(old, itemId=6010, stats=[dict(type=45, value=40)])
        self.view['gearTemplates']['6010'] = strong
        self.view['metadata'].append(dict(strong))
        self.view['equipment'][17] = dict(slot=17, slotKnown=True)
        self.equip(10, strong['itemId'])
        self.equip(11, old['itemId'])
        self.view['equipment'][11]['itemGuid'] = '4611686018427387906'
        placements = []
        for slot in (10, 11):
            worn = self.view['equipment'][slot]
            removed = dict(equipmentSlot=slot, itemGuid=worn['itemGuid'], entry=worn['entry'])
            placements.append(dict(equipmentSlot=slot, incumbentItemGuid=worn['itemGuid'],
                incumbentEntry=worn['entry'], mechanicalExecutable=True, displaced=[removed]))
        self.view['gearPlacements'] = {'6000': dict(placements=placements)}
        decision = self.tick()
        self.assertEqual((decision['action']['choice'], decision['assessment']['equipmentSlot']), ('need', 11))

    def test_complete_suffix_offer_and_observed_instance_use_the_same_reference(self):
        import enchantment_reference as reference
        item = self.view['metadata'][0]
        item['stats'] = []
        self.equip(4, 5001)
        self.view['metadata'].append(armor(5001, stats=[dict(type=5, value=6)]))
        meta = reference.metadata()
        refs = dict(available=True, build=meta['build'], indexSha256=meta['indexSHA256'], scope=meta['scope'],
                    randomSuffixes={'10': reference.suffix(10)},
                    enchantments={str(i):reference.lookup(i) for i in (2804,2805)})
        self.view['references'] = refs
        self.view['offers'][0].update(randomProperty=2**32-10, randomSuffix=15)
        self.assertEqual(self.tick()['action']['choice'], 'need')
        # The same now-observed suffix in the worn item removes the apparent gain.
        self.view['offers'][0].update(rollGuid=str(int(GUID)+1), randomProperty=0, randomSuffix=0)
        self.view['equipment'][4].update(hasEnhancements=True, enhancementDetails=dict(
            propertySeedKnown=True, propertySeed=15, randomPropertyIdKnown=True, randomPropertyId=-10,
            idKnownMask=4095, durationKnownMask=4095, chargesKnownMask=4095,
            enchantments=[dict(slot=7, id=2804), dict(slot=8, id=2805)]))
        self.assertEqual(self.tick()['action']['choice'], 'disenchant')
        self.view['offers'][0].update(rollGuid=str(int(GUID)+2), remainingMs='1500')
        self.view['equipment'][4]['enhancementDetails']['idKnownMask'] = 4094
        decision = self.tick()
        self.assertEqual((decision['action']['choice'], decision['assessment']['reason']),
                         ('pass', 'complete_native_enhancement_fields_required'))
        self.view['equipment'][4]['enhancementDetails']['idKnownMask'] = 4095
        self.view['equipment'][4]['enhancementDetails']['enchantments'][0]['id'] = 15
        self.view['offers'][0].update(rollGuid=str(int(GUID)+3))
        decision = self.tick()
        self.assertEqual((decision['action']['choice'], decision['assessment']['reason']),
                         ('pass', 'observed_random_slot_does_not_match_reference'))

    def test_changed_join_never_falls_back_to_a_legacy_offer(self):
        self.view['reason'] = 'gear_placement_observation_changed'
        self.view['offers'][0]['remainingMs'] = '1'
        self.assertNotIn('action', self.tick())

    def robe_observation(self):
        old, new = self.wand_observation()
        for item in (old, new, *self.view['metadata']):
            item.update(itemClass=4, subclass=1, inventoryType=20, armor=12,
                        delayMs=0, damages=[], rangeModifier=0, comparisonPropertiesKnown=True)
        self.view['metadata'][0]['armorComparisonKnown'] = True
        self.view['skills'] = [dict(skillId=415, value=75, maxValue=75)]
        self.view['equipment'][17] = dict(slot=17, slotKnown=True)
        self.equip(4, old['itemId'])
        return old, new

    def test_permanent_spell_on_a_robe_uses_the_same_role_score(self):
        self.robe_observation()
        decision = self.tick()
        self.assertEqual((decision.get('action') or {}).get('choice'), 'need')
        self.assertAlmostEqual(decision['assessment']['comparison']['scoreGain'], 32)

    def test_robe_with_unresolved_comparison_is_kept(self):
        for field in ('comparisonPropertiesKnown', 'itemSpellsKnown'):
            with self.subTest(field=field):
                self.setUp()
                old, new = self.robe_observation()
                new[field] = False
                self.view['offers'][0]['remainingMs'] = '1500'
                decision = self.tick()
                self.assertEqual(decision['assessment']['classification'], 'unknown')
                self.assertEqual(decision['action']['choice'], 'pass')

    def test_unvalued_wand_effect_cannot_be_disenchanted_at_the_deadline(self):
        for fault in ('absent_query', 'on_use', 'proc', 'unrecognized_aura', 'unmatched_spell_power',
                      'conditional', 'variable_dice', 'stacking', 'old_client', 'stale_template', 'hidden_properties'):
            with self.subTest(fault=fault):
                self.setUp()
                old,new = self.wand_observation()
                spell = new['itemSpells'][0]
                if fault == 'absent_query': del self.view['gearTemplates']
                elif fault == 'on_use': spell['trigger'] = 0
                elif fault == 'proc': spell['trigger'] = 2
                elif fault == 'unrecognized_aura': spell['effects'][0]['aura'] = 100
                elif fault == 'unmatched_spell_power': spell['effects'][0]['points'] = 9
                elif fault == 'conditional': spell['conditions'][0] = 1
                elif fault == 'variable_dice': spell['effects'][0]['dice'] = 2
                elif fault == 'stacking': new['itemSpells'][1] = dict(spell, slot=1)
                elif fault == 'old_client': spell['clientDefinitionKnown'] = False
                elif fault == 'stale_template': new['itemId'] = old['itemId']
                else: new['weaponComparisonKnown'] = False
                decision = self.tick()
                self.assertNotIn('action', decision)
                self.assertTrue(decision['assessment']['reason'])
                self.view['offers'][0]['remainingMs'] = '1500'
                self.assertEqual(self.tick()['action']['choice'], 'pass')

    def test_weapon_never_invents_missing_actual_proficiency_or_generic_coverage(self):
        for fault in ('proficiency', 'coverage'):
            with self.subTest(fault=fault):
                self.setUp()
                self.view['metadata'] = [weapon()]
                self.view['offers'][0]['itemEntry'] = 6000
                if fault == 'coverage':
                    self.view['metadata'][0]['armorComparisonKnown'] = False
                    self.view['skills'].append(dict(skillId=173, value=50, maxValue=75))
                self.assert_wait_then_fallback()

    def test_shared_scorer_refuses_zero_damage_weapon_even_for_empty_mainhand(self):
        self.view['metadata'] = [weapon(damages=[])]
        self.view['offers'][0]['itemEntry'] = 6000
        self.view['skills'].append(dict(skillId=173, value=50, maxValue=75))
        self.assert_wait_then_fallback()

    def test_staff_with_occupied_or_unknown_offhand_waits(self):
        self.view['metadata'] = [weapon(subclass=10, inventoryType=17)]
        self.view['offers'][0]['itemEntry'] = 6000
        self.view['skills'].append(dict(skillId=136, value=50, maxValue=75))
        self.equip(16, 6001)
        self.assert_wait_then_fallback()

    def test_proto3_zero_damage_minimum_and_known_empty_head_slot_are_preserved(self):
        self.view['metadata'] = [weapon(damages=[dict(maximum=10)])]
        self.view['offers'][0]['itemEntry'] = 6000
        self.view['skills'].append(dict(skillId=173, value=50, maxValue=75))
        self.assertEqual(self.tick()['action']['choice'], 'need')
        self.setUp()
        self.view['metadata'][0]['inventoryType'] = 1
        self.view['equipment'][0].pop('slot')
        self.choice('need')

    def test_duplicate_unknown_stats_or_multiple_offered_items_wait(self):
        for fault in ('duplicate', 'unsupported', 'count'):
            with self.subTest(fault=fault):
                self.setUp()
                if fault == 'duplicate':
                    self.view['metadata'][0]['stats'].append(dict(type=5, value=2))
                elif fault == 'unsupported':
                    self.view['metadata'][0]['stats'][0]['type'] = 41
                else:
                    self.view['offers'][0]['itemCount'] = 2
                self.assert_wait_then_fallback()

    def test_order_uses_earliest_deadline_then_full_decimal_guid(self):
        smaller, later = str(int(GUID)-1), str(int(GUID)+1)
        self.view['offers'] = [self.offer(rollGuid=later, remainingMs='55000'),
            self.offer(rollGuid=GUID, remainingMs='50000'), self.offer(rollGuid=smaller, remainingMs='50000')]
        self.assertEqual(self.tick()['action']['rollGuid'], smaller)
        self.assertEqual(self.tick()['action']['rollGuid'], GUID)
        self.assertEqual(self.tick()['action']['rollGuid'], later)

    def test_only_the_same_final_action_object_can_commit_a_vote(self):
        self.source = self.compose(self.gear_source, """
    local copy={}
    for k,v in pairs(result.action or {}) do copy[k]=v end
    policy.commit(copy)
    policy.commit(result.action)
""")
        self.assertEqual(self.tick()['action']['choice'], 'need')
        self.assertFalse(self.checkpoint['data']['reservations'])
        self.source = self.compose(self.gear_source)
        self.choice('need')
        self.assertNotIn('action', self.tick())

    def test_reevaluation_and_import_discard_only_the_ephemeral_proposal(self):
        for discard in ('policy.decide({input={}})',
                'assert(policy.import_state(policy.export_state()))'):
            with self.subTest(discard=discard):
                self.setUp()
                self.source = self.compose(self.gear_source, discard+'; policy.commit(result.action)')
                self.assertEqual(self.tick()['action']['choice'], 'need')
                self.assertFalse(self.checkpoint['data']['reservations'])
                self.source = self.compose(self.gear_source)
                self.choice('need')
                self.assertNotIn('action', self.tick())

    def test_consumed_offer_survives_export_import_lost_reply_and_repeated_observation(self):
        self.choice('need')
        self.assertNotIn('action', self.tick())
        self.assertNotIn('action', self.tick(new_event=False))
        self.view['offers'][0]['available'] = False
        self.view['offers'][0]['phase'] = 'vote_reserved'
        self.assertNotIn('action', self.tick())
        self.view['offers'] = [self.offer(rollGuid=str(int(GUID)+1))]
        self.assertIn('action', self.tick())

    def test_observation_sequence_must_exist_and_match_the_consumed_event(self):
        for sequence in (None, '0', '2', '01', 1):
            with self.subTest(sequence=sequence):
                frame = dict(session_id='aw-roll-test', input=dict(kind='loot_roll', observationSequence='1'),
                    events=[dict(kind='loot_roll_observation', value=self.view)])
                if sequence is not None:
                    frame['events'][0]['sequence'] = sequence
                output = self.bridge.evaluate(self.source, frame)
                self.assertNotIn('action', output['decision'])

    def test_unknown_offer_cannot_be_disenchanted_and_pass_is_explicit(self):
        self.view['metadata'] = []
        self.view['offers'][0]['offeredMask'] = 8
        self.assertNotIn('action', self.tick())
        self.view['offers'][0]['remainingMs'] = '1'
        self.assertNotIn('action', self.tick())
        self.setUp()
        self.view['offers'][0]['offeredMask'] = 1
        self.choice('pass')  # Complete facts, but no eligible positive choice.

    def test_malformed_or_replaced_visit_and_expired_offer_do_not_act(self):
        for fault in ('visit', 'guid', 'duplicate', 'expired', 'mask', 'metadata_duplicate'):
            with self.subTest(fault=fault):
                self.setUp()
                if fault == 'visit':
                    self.view['offers'][0]['visitId'] = '4'
                elif fault == 'guid':
                    self.view['offers'][0]['rollGuid'] = '017379390973850719988'
                elif fault == 'duplicate':
                    self.view['offers'].append(copy.deepcopy(self.view['offers'][0]))
                elif fault == 'expired':
                    self.view['offers'][0]['remainingMs'] = '0'
                elif fault == 'mask':
                    self.view['offers'][0]['offeredMask'] = 16
                else:
                    self.view['metadata'].append(armor())
                self.assertNotIn('action', self.tick())
        self.setUp()
        self.choice('need')
        self.view['selfGuid'] = '5'
        self.view['offers'][0]['rollGuid'] = '99'
        self.assertNotIn('action', self.tick())

    def test_bounded_sixteen_offers_and_complete_equipment_use_real_evaluator(self):
        self.view['offers'] = [self.offer(rollGuid=str(int(GUID)+i), revision=str(i+1)) for i in range(16)]
        self.view['skills'] = [dict(skillId=415, value=75, maxValue=75)]+[
            dict(skillId=i+1000, value=1, maxValue=1) for i in range(127)]
        self.assertIn('action', self.tick())
        self.view['offers'].append(self.offer(rollGuid='999'))
        self.assertNotIn('action', self.tick())


if __name__ == '__main__':
    unittest.main()
