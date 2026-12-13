import argparse,os,types,unittest
from pathlib import Path
import gm_consumables as gc
import gm_tasks as gm

POLICY=gm.ROOT/'behaviors/gm-consumables.lua'

class TargetFactsTests(unittest.TestCase):
    def test_own_observed_class_and_level_are_used(self):
        own=dict(guid='91',present=True,classKnown=True,classId=1,levelKnown=True,level=57)
        self.assertEqual(gc.target_facts(own),dict(classId=1,level=57,observed=True))
    def test_unobserved_player_needs_explicit_class_and_level(self):
        with self.assertRaisesRegex(ValueError,'consumables_target_class_unobserved'):gc.target_facts({})
        with self.assertRaisesRegex(ValueError,'consumables_target_level_unobserved'):gc.target_facts({},class_id=5)
        self.assertEqual(gc.target_facts({},5,56),dict(classId=5,level=56,observed=False))
    def test_unknown_or_absent_self_is_not_trusted(self):
        for own in (dict(present=False,classKnown=True,classId=1,levelKnown=True,level=57),dict(present=True,classId=1,level=57)):
            with self.subTest(own=own),self.assertRaises(ValueError):gc.target_facts(own)

class GiveTests(unittest.TestCase):
    ITEMS=[dict(itemId=13446,count=10,kind='healing_potion',name='Major Healing Potion'),
        dict(itemId=13510,count=2,kind='flask',name='Flask of the Titans')]
    def test_one_name_addressed_additem_per_row(self):
        calls=[]
        def execute(command):calls.append(command);return dict(commandTransportWritten=True,completion='sent')
        sent=gc.give(execute,self.ITEMS,'Eviljoel')
        self.assertEqual(calls,['.additem Eviljoel 13446 10','.additem Eviljoel 13510 2'])
        self.assertTrue(all(row['commandTransportWritten'] for row in sent))
    def test_stops_at_the_first_command_that_was_not_written(self):
        calls=[]
        def execute(command):calls.append(command);return dict(commandTransportWritten=False,commandError='stale_session')
        sent=gc.give(execute,self.ITEMS,'Eviljoel')
        self.assertEqual(len(calls),1);self.assertEqual(sent[0]['commandError'],'stale_session')
    def test_a_raise_part_way_keeps_the_rows_already_sent(self):
        calls=[]
        def execute(command):
            calls.append(command)
            if len(calls)==2:raise RuntimeError('rpc lost')
            return dict(commandTransportWritten=True,completion='sent')
        sent=gc.give(execute,self.ITEMS,'Eviljoel')
        self.assertEqual([row['commandTransportWritten'] for row in sent],[True,False])
        self.assertEqual(sent[1]['completion'],'unknown');self.assertIn('rpc lost',sent[1]['commandError'])
    def test_dry_run_and_player_flags_are_refused_by_other_subcommands(self):
        import contextlib,io
        for argv in (['execute','--dry-run','--rpc-url','u','--transport','t','--session-id','s','--gm-command','.gm on'],
                ['select','--dry-run','--select-guid','3'],['revive-party','--dry-run'],['inspect','--player-name','Eviljoel']):
            with self.subTest(argv=argv),contextlib.redirect_stderr(io.StringIO()),self.assertRaises(SystemExit):gm.main(argv)
    def test_a_name_is_required_so_items_cannot_fall_back_to_the_gm(self):
        for name in (None,'','91','Evil joel','.additem'):
            with self.subTest(name=name),self.assertRaises(ValueError):gc.give(lambda c:self.fail('sent'),self.ITEMS,name)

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
    def args(self,**kw):
        base=dict(player_name='Eviljoel',player_rpc=None,rpc_url=None,session_id=None,transport=None,gm_guid=None,class_id=None,level=None,
            consumables_policy=POLICY,policy_binary=Path(os.environ['BUDDY_LUAPOLICY_TEST_BINARY']),dry_run=False)
        base.update(kw);return argparse.Namespace(**base)
    def test_dry_run_command_sends_nothing(self):
        def execute(*_):raise AssertionError('dry run must not send')
        out=gm.add_consumables(self.args(class_id=1,level=57,dry_run=True),execute=execute)
        self.assertTrue(out['dryRun']);self.assertNotIn('sent',out);self.assertFalse(out['gameEffectClaimed'])
    def test_command_gives_the_named_player_the_kit_for_its_own_observed_class(self):
        own=dict(guid='91',present=True,classKnown=True,classId=1,levelKnown=True,level=57)
        rpc=types.SimpleNamespace(call=lambda method,params:dict(self=own))
        sent=[]
        def execute(command):sent.append(command);return dict(commandTransportWritten=True,completion='sent')
        out=gm.add_consumables(self.args(),player_rpc=rpc,execute=execute)
        self.assertTrue(out['allCommandsWritten']);self.assertEqual(out['target'],dict(classId=1,level=57,observed=True))
        self.assertIn('.additem Eviljoel 13446 10',sent);self.assertEqual(len(sent),len(out['items']))
    def test_command_refuses_a_malformed_name_before_reading_anything(self):
        with self.assertRaises(ValueError):gm.add_consumables(self.args(player_name='91',class_id=1,level=57),execute=lambda c:self.fail('sent'))

if __name__=='__main__':unittest.main()
