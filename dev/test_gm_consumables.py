import argparse,os,types,unittest
from pathlib import Path
import gm_consumables as gc
import gm_tasks as gm

POLICY=gm.ROOT/'behaviors/gm-consumables.lua'

class TargetFactsTests(unittest.TestCase):
    def test_observed_class_and_level_are_used(self):
        world=dict(nearbyPlayers=[dict(guid='91',present=True,classKnown=True,classId=1,levelKnown=True,level=57)])
        self.assertEqual(gc.target_facts(world,'91'),dict(classId=1,level=57,observed=True))
    def test_unobserved_player_needs_explicit_class_and_level(self):
        with self.assertRaisesRegex(ValueError,'consumables_target_class_unobserved'):gc.target_facts({},'91')
        with self.assertRaisesRegex(ValueError,'consumables_target_level_unobserved'):gc.target_facts({},'91',class_id=5)
        self.assertEqual(gc.target_facts({},'91',5,56),dict(classId=5,level=56,observed=False))
    def test_absent_or_other_player_is_not_the_target(self):
        world=dict(nearbyPlayers=[dict(guid='92',present=True,classKnown=True,classId=5,levelKnown=True,level=56),
            dict(guid='91',present=False,classKnown=True,classId=1,levelKnown=True,level=57)])
        with self.assertRaises(ValueError):gc.target_facts(world,'91')

class GiveTests(unittest.TestCase):
    ITEMS=[dict(itemId=13446,count=10,kind='healing_potion',name='Major Healing Potion'),
        dict(itemId=13510,count=2,kind='flask',name='Flask of the Titans')]
    def test_one_additem_per_row_to_the_selected_player(self):
        calls=[]
        def execute(command,guid):calls.append((command,guid));return dict(commandTransportWritten=True,completion='sent')
        sent=gc.give(execute,self.ITEMS,'91')
        self.assertEqual(calls,[('.additem 13446 10','91'),('.additem 13510 2','91')])
        self.assertTrue(all(row['commandTransportWritten'] for row in sent))
    def test_stops_at_the_first_command_that_was_not_written(self):
        calls=[]
        def execute(command,guid):calls.append(command);return dict(commandTransportWritten=False,commandError='selection_not_observed')
        sent=gc.give(execute,self.ITEMS,'91')
        self.assertEqual(len(calls),1);self.assertEqual(sent[0]['commandError'],'selection_not_observed')

class SelectValidationTests(unittest.TestCase):
    def bridge(self,result):return types.SimpleNamespace(evaluate=lambda source,value:result)
    def test_refusal_and_malformed_rows_send_nothing(self):
        for result in (dict(available=False,reason='no_consumable_kit_for_class'),dict(available=True,items=[]),
                dict(available=True,items=[dict(itemId=0,count=1)]),dict(available=True,items=[dict(itemId=5,count=999)]),
                dict(available=True,items=[dict(itemId=5,count=1),dict(itemId=5,count=1)]),
                dict(available=True,items=[dict(itemId=5.5,count=1)])):
            with self.subTest(result=result),self.assertRaises(ValueError):gc.select(self.bridge(result),'return {}',1,57)
    def test_whole_lua_numbers_are_accepted(self):
        rows=gc.select(self.bridge(dict(available=True,items=[dict(itemId=13446.0,count=10.0,kind='healing_potion',name='Major Healing Potion')])),'return {}',1,57)
        self.assertEqual(rows,[dict(itemId=13446,count=10,kind='healing_potion',name='Major Healing Potion')])

@unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'),'compiled typed bridge not requested')
class KitPolicyTests(unittest.TestCase):
    def kit(self,class_id,level):
        bridge=gm.task_bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'],gm.ROOT/'modules')
        return gc.select(bridge,POLICY.read_text(),class_id,level)
    def names(self,class_id,level):return {row['name'] for row in self.kit(class_id,level)}
    def test_every_class_gets_a_bounded_kit_without_duplicates(self):
        for class_id in (1,2,3,4,5,6,7,8,9,11):
            for level in (1,20,45,60,80):
                with self.subTest(class_id=class_id,level=level):
                    rows=self.kit(class_id,level)
                    self.assertEqual(len({row['itemId'] for row in rows}),len(rows))
                    self.assertIn('healing_potion',{row['kind'] for row in rows})
    def test_kit_follows_class_role(self):
        warrior,priest,rogue,mage=self.names(1,57),self.names(5,56),self.names(4,57),self.names(8,60)
        self.assertLessEqual({'Major Healing Potion','Flask of the Titans','Elixir of Superior Defense','Elemental Sharpening Stone'},warrior)
        self.assertNotIn('Major Mana Potion',warrior)
        self.assertLessEqual({'Major Mana Potion','Flask of Distilled Wisdom','Brilliant Mana Oil','Nightfin Soup'},priest)
        self.assertLessEqual({'Instant Poison V','Deadly Poison IV','Elixir of the Mongoose','Grilled Squid'},rogue)
        self.assertLessEqual({'Flask of Supreme Power','Brilliant Wizard Oil','Greater Arcane Elixir'},mage)
    def test_level_limits_the_tier(self):
        low=self.names(8,12)
        self.assertIn('Healing Potion',low);self.assertIn('Minor Mana Potion',low)
        self.assertFalse({'Major Healing Potion','Flask of Supreme Power','Brilliant Wizard Oil'}&low)
    def test_unknown_class_is_refused(self):
        with self.assertRaisesRegex(ValueError,'no_consumable_kit_for_class'):self.kit(10,60)
    def test_dry_run_command_sends_nothing(self):
        args=argparse.Namespace(select_guid='91',rpc_url=None,session_id=None,transport=None,gm_guid=None,class_id=1,level=57,
            consumables_policy=POLICY,policy_binary=Path(os.environ['BUDDY_LUAPOLICY_TEST_BINARY']),dry_run=True)
        def execute(*_):raise AssertionError('dry run must not send')
        out=gm.add_consumables(args,execute=execute)
        self.assertTrue(out['dryRun']);self.assertNotIn('sent',out);self.assertFalse(out['gameEffectClaimed'])
    def test_command_gives_the_observed_player_its_kit(self):
        world=dict(self=dict(guid='96',present=True),nearbyPlayers=[dict(guid='91',present=True,classKnown=True,classId=1,levelKnown=True,level=57)])
        rpc=types.SimpleNamespace(call=lambda method,params:world if method=='buddy-world.snapshot' else dict(sessionId='aw-1',selfGuid='96'))
        sent=[]
        def execute(command,guid):sent.append((command,guid));return dict(commandTransportWritten=True,completion='sent')
        args=argparse.Namespace(select_guid='91',rpc_url='http://127.0.0.1:1/rpc',session_id='aw-1',transport=None,gm_guid='96',class_id=None,level=None,
            consumables_policy=POLICY,policy_binary=Path(os.environ['BUDDY_LUAPOLICY_TEST_BINARY']),dry_run=False)
        out=gm.add_consumables(args,rpc=rpc,execute=execute)
        self.assertTrue(out['allCommandsWritten']);self.assertEqual(out['target'],dict(classId=1,level=57,observed=True))
        self.assertIn(('.additem 13446 10','91'),sent);self.assertEqual(len(sent),len(out['items']))

if __name__=='__main__':unittest.main()
