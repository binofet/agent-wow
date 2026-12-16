"""Exercise the accepted Lua supply policy and real adapter, with fake game RPCs."""
import copy
import hashlib
import io
import importlib.machinery
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import party_mana_supply as supply
from class_policy import bundle_source as class_bundle_source


def observation(guid,count,x,level=20):
    sid=f'aw-{guid}'
    player=dict(guid=str(guid),present=True,aliveKnown=True,alive=True,unitFlagsKnown=True,
        mapKnown=True,mapId=34,levelKnown=True,level=level,positionKnown=True,x=x,power=100,
        maxPower=100,powerKnown=True)
    bags=[dict(bag=i,slotKnown=True,contentsKnown=True,slotCount=1 if i==0 else 0,
        slots=[dict(bag=0,slot=0)] if i==0 else []) for i in range(5)]
    return dict(world=dict(self=player,owner=dict(player,guid='3'),inventoryKnown=True,inventoryRevision='5',inventoryBags=bags),
        party=dict(sessionId=sid,group=dict(known=True,inGroup=True,groupGuid='77',
            members=[dict(guid=str(guid),self=True,online=True),dict(guid='3',online=True)])),
        actions=dict(sessionId=sid,selfGuid=str(guid)),
        inventory=dict(sessionId=sid,selfGuid=str(guid),inventoryKnown=True,inventoryRevision='5',
            manaDrinkCount=count,inventoryBags=bags),
        trade=dict(sessionId=sid,phase='IDLE',revision='2',completedTrades='0'))


def carried(mage,entry,count):
    mage['world'].update(backpackKnown=True,backpackRevision='5',backpack=[dict(entry=entry,
        stackCount=count,metadataKnown=True,slot=8,itemGuid=str(0x4000000000000001))])


class SupplyTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        root=Path(__file__).resolve().parents[1]
        binary=Path(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY',root/'data/bin/luapolicy'))
        if not binary.is_file():raise RuntimeError('Actual Lua evaluator required; set BUDDY_LUAPOLICY_TEST_BINARY')
        cls.root=root;cls.lua=(root/'behaviors/mana-supply.lua').read_text()
        cls.dependencies = class_bundle_source(root / 'behaviors') + (
            'local disposal=(function()\n' + (root / 'behaviors/item-disposal.lua').read_text()
            + '\nend)()\nlocal gear=(function()\n' + (root / 'behaviors/gear.lua').read_text() + '\nend)()\n')
        cls.bridge=supply.runtime.Bridge(binary,root/'modules',value_bytes=supply.VALUE_BYTES,execution_ms=1000)

    def setUp(self):
        self.mira=observation(4,18,0);self.arlen=observation(1,0,3);self.nix=observation(8,16,4)
        self.observations={8086:self.arlen,8087:self.mira,8402:self.nix};self.calls=[]
        self.source=self.dependencies+'local m=(function()\n'+self.lua+'\nend)()\nreturn {mana_supply_plan=function(input)return m.plan(input,disposal,gear)end}'
        self.generation=1;self.gift_available=True;self.fail_method=None;self.replace_body=None
        self.toolkit=dict(sessionId='aw-4',selfGuid='4',spellbookKnown=True,spellbookRevision='7',spells=[
            dict(familyId=5504,createdItemEntry=item,rank=rank,spellId=spell)
            for rank,spell,item in [(2,5505,2288),(3,5506,2136)]])
        self.metadata={entry:dict(itemId=entry,available=True,requiredLevel=level,
            rawTemplateFacts=dict(maxStackCount=20)) for entry,level in [(2288,5),(2136,15)]}
        self.refresh_world()

    def refresh_world(self):
        for view in self.observations.values():
            view['world']['nearbyPlayers']=[other['world']['self'] for other in self.observations.values() if other is not view]

    def revision(self):return hashlib.sha256(self.source.encode()).hexdigest()

    def catalog(self,port):
        view=self.observations[port];guid=view['actions']['selfGuid']
        fields=lambda values:[dict(name=name,kind=kind,repeated=False,map=False,optional=False,required=False) for name,kind in values]
        methods=[dict(name='buddy-actions.create_item',effect='mutation',inputType='CreateItem'),
            dict(name='buddy-trade.state',effect='read',outputType='TradeState')]
        methods.append(dict(name='buddy-trade.destroy_junk',effect='mutation',inputType='Junk'))
        if self.gift_available:methods.append(dict(name='buddy-trade.water_gift',effect='mutation',inputType='Gift',outputType='TradeState'))
        return dict(sessionId=view['actions']['sessionId'],characterGuid=guid,revision='c'*64,methods=methods,
            messages=dict(TradeState=dict(fields=fields([('sessionId','string'),('revision','uint64'),('phase','enum'),('transportWrites','uint64'),('completedTrades','uint64')])),CreateItem=dict(fields=fields([('sessionId','string'),('selfGuid','uint64'),('spellId','uint32')])),
                Junk=dict(fields=fields([('sessionId','string'),('revision','uint64'),('backpackRevision','uint64'),
                    ('backpackSlot','uint32'),('expectedItemGuid','uint64'),('inventoryRevision','uint64'),('sourceBag','uint32'),('sourceSlot','uint32')])),
                Gift=dict(fields=fields([('sessionId','string'),('revision','uint64'),('partnerGuid','uint64'),
                    ('itemEntry','uint32'),('itemCount','uint32'),('expectedItemGuid','uint64'),
                    ('backpackRevision','uint64'),('backpackSlot','uint32'),('inventoryRevision','uint64'),
                    ('sourceBag','uint32'),('sourceSlot','uint32')]))))

    def rpc(self,port,method,params):
        view=self.observations[port];actions=view['actions']
        if method=='session.policy_source':return dict(sessionId='aw-4',characterGuid='4',source=self.source,
            revision=self.revision(),generation=str(self.generation),sourceLimitBytes=8*1024*1024)
        if method=='session.attach':return dict(sessionId='aw-4',characterGuid='4',
            policy=dict(revision=self.revision(),generation=str(self.generation)))
        if method=='session.describe':return self.catalog(port)
        if method=='buddy-actions.status':return dict(actions,sessionId='replacement') if self.replace_body==port else dict(actions)
        if method=='buddy-actions.spell_toolkit':return copy.deepcopy(self.toolkit)
        if method=='buddy-trade.lookup_items':return dict(sessionId='aw-4',items=[self.metadata[i] for i in params['itemIds'] if i in self.metadata])
        self.calls.append((port,method,copy.deepcopy(params)))
        if method==self.fail_method:raise OSError('Reply lost after possible native write')
        if method=='buddy-trade.water_gift':
            view['trade'].update(waterGiftArmed=True,partnerGuid=params['partnerGuid'],revision=str(int(view['trade'].get('revision','0'))+1))
            return copy.deepcopy(view['trade'])
        if method=='buddy-trade.destroy_junk':return copy.deepcopy(view['trade'])
        self.assertEqual(method,'buddy-actions.create_item')
        entry=next((row['createdItemEntry'] for row in self.toolkit['spells'] if row['spellId']==params['spellId']),0)
        return dict(actions,lastSpellOperation=dict(capability='create_item',spellId=params['spellId'],phase='waiting_server',
            transportWritten=True,createdItemEntry=entry,baselineInventoryRevision=view['world']['inventoryRevision']))

    def turn(self,state=None,now=1000,bridge=None,persist=None):
        return supply.maintain_supply(self.rpc,self.observations,state if state is not None else {},
            bridge=bridge or self.bridge,now_ms=now,persist=persist)

    def gift(self):
        state={};self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.assertEqual(self.turn(state),'water_gift_offer_requested');return state

    def correlate_completed_gift(self,state):
        p=state['memory']['pending']
        self.mira['trade']['ownRequestedItems']=[dict(itemGuid=p['itemGuid'],entry=p['entry'],count=p['count'],metadataKnown=True)]
        self.arlen['trade']['partnerItems']=[dict(entry=p['entry'],count=p['count'],metadataKnown=True)]

    def cleanup_fixture(self):
        carried(self.mira,2136,8)
        row=self.arlen['inventory']['inventoryBags'][0]['slots'][0]
        row.update(entry=900,stackCount=2,itemGuid=str(0x4000000000000042),metadataKnown=True,
            enhancementsKnown=True,hasEnhancements=False)
        self.metadata[900]=dict(itemId=900,available=True,itemClass=15,sellPrice=5,rawTemplateFacts={})
        self.arlen['world'].update(selfQuestLogKnown=True,selfQuestLogRevision='7',selfQuestLog=[dict(slot=i) for i in range(25)])
        self.arlen['journal']=dict(sessionId='aw-1',questLogRevision='7',entries=[])
        self.arlen['trade'].update(backpackKnown=True,backpackRevision='5')
        return row

    def test_omitted_proto3_zero_trade_revision_on_both_bodies(self):
        carried(self.mira,2136,8)
        self.mira['trade'].pop('revision');self.arlen['trade'].pop('revision')
        original=copy.deepcopy(self.observations)
        decision,_,_=supply._evaluate(self.rpc,self.observations,{},self.bridge,1000)
        self.assertEqual(self.observations,original)
        self.assertEqual(decision['action']['params']['revision'],'0')
        self.gift()
        self.assertEqual([(port,method,params['revision']) for port,method,params in self.calls],
            [(8086,'buddy-trade.water_gift','0'),(8087,'buddy-trade.water_gift','0')])

    def test_missing_state_schema_or_malformed_receiver_sends_nothing(self):
        carried(self.mira,2136,8)
        self.mira['trade'].pop('revision');self.arlen['trade'].pop('revision')
        original_catalog=self.catalog
        def missing(port):
            result=original_catalog(port);result['messages'].pop('TradeState');return result
        self.catalog=missing;state={}
        self.assertEqual(self.turn(state),'water_supply_unavailable')
        self.assertEqual(state['error'],'current_reflected_trade_state_revision_required')
        self.assertEqual(self.calls,[])
        self.catalog=original_catalog;self.arlen['trade']['revision']='bad';state={}
        self.assertEqual(self.turn(state),'water_supply_unavailable')
        self.assertEqual(state['error'],'installed_supply_field_type_required:revision')
        self.assertEqual(self.calls,[])

    def test_missing_zero_requires_current_state_and_singular_uint64_schema(self):
        catalog=self.catalog(8087);identity=supply._identity(self.mira,4)
        for fault in ('missing_schema','wrong_kind','repeated','map','optional','required','hasDefault','oneof','missing_presence','sid','state'):
            view=copy.deepcopy(self.mira);view['trade'].pop('revision');schema=copy.deepcopy(catalog)
            field=schema['messages']['TradeState']['fields'][1]
            if fault=='missing_schema':schema['messages'].pop('TradeState')
            elif fault=='wrong_kind':field['kind']='string'
            elif fault in ('repeated','map','optional','required','hasDefault'):field[fault]=True
            elif fault=='oneof':field['oneof']='selected'
            elif fault=='missing_presence':field.pop('optional')
            elif fault=='sid':view['trade']['sessionId']='other'
            else:view.pop('trade')
            before=copy.deepcopy(view)
            with self.assertRaisesRegex(supply.runtime.Error,'current_reflected_trade_state_revision_required'):
                supply._trade_state_revision(view,schema,identity)
            self.assertEqual(view,before)
        omitted_default=copy.deepcopy(self.mira);omitted_default['trade'].pop('revision')
        normal=copy.deepcopy(catalog);normal['messages']['TradeState']['fields'][1].pop('hasDefault',None)
        supply._trade_state_revision(omitted_default,normal,identity)
        self.assertEqual(omitted_default['trade']['revision'],'0')
        for value in ('','bad',None,0,'19'):
            view=copy.deepcopy(self.mira);view['trade']['revision']=value
            supply._trade_state_revision(view,catalog,identity)
            self.assertEqual(view['trade']['revision'],value)
            action=dict(id='test',method='buddy-trade.water_gift',params=dict(sessionId=identity['sessionId'],revision=value))
            if value=='19':supply._validate_action(action,catalog,identity)
            else:
                with self.assertRaisesRegex(supply.runtime.Error,'installed_supply_field_type_required:revision'):
                    supply._validate_action(action,catalog,identity)

    def test_carried_water_goes_to_empty_caster_through_two_correlated_lua_turns(self):
        carried(self.mira,2136,8);self.gift()
        self.assertEqual([call[:2] for call in self.calls],[(8086,'buddy-trade.water_gift'),(8087,'buddy-trade.water_gift')])
        self.assertEqual(self.calls[1][2]['partnerGuid'],'1')
        self.assertEqual(self.calls[1][2]['expectedItemGuid'],str(0x4000000000000001))
        self.assertEqual(self.calls[1][2]['backpackSlot'],8)

    def test_own_reserve_and_recipient_level_choose_current_compatible_rank(self):
        carried(self.mira,2288,14);self.arlen['world']['self']['level']=14
        self.arlen['inventory']['manaDrinkCount']=1
        self.assertEqual(self.turn(),'conjure_requested')
        self.assertEqual(self.calls,[(8087,'buddy-actions.create_item',dict(sessionId='aw-4',selfGuid='4',spellId=5505))])

    def test_empty_peer_can_receive_small_whole_stack_without_waiting_for_a_second_conjure(self):
        self.mira['inventory']['manaDrinkCount']=3;carried(self.mira,2136,3)
        self.gift();self.assertEqual(self.calls[1][2]['itemCount'],3)

    def test_rank_selection_uses_arbitrary_new_projected_learned_id_without_python_spell_list(self):
        self.toolkit['spells'].append(dict(familyId=5504,createdItemEntry=7777,rank=9,spellId=4294967294))
        self.metadata[7777]=dict(itemId=7777,available=True,requiredLevel=15,rawTemplateFacts=dict(maxStackCount=20))
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[0][2]['spellId'],4294967294)

    def test_fighting_distant_or_resting_peers_do_not_start_supply(self):
        for change in [dict(x=15),dict(unitFlags=0x80000)]:
            with self.subTest(change=change):
                original=copy.deepcopy(self.arlen['world']['self']);self.arlen['world']['self'].update(change)
                self.assertEqual(self.turn(),'water_stock_sufficient');self.arlen['world']['self'].update(original)
        self.arlen['mana_rest_active']=True;self.assertEqual(self.turn(),'water_stock_sufficient')
        self.arlen['mana_rest_active']=False;self.mira['mana_rest_active']=True;self.assertEqual(self.turn(),'mage_busy')
        self.assertEqual(self.calls,[])

    def test_full_bags_and_observed_partial_stack_capacity(self):
        carried(self.mira,2136,6);row=self.arlen['inventory']['inventoryBags'][0]['slots'][0]
        row.update(entry=117,stackCount=5,metadataKnown=True,itemGuid='11')
        state={};self.assertEqual(self.turn(state),'cleanup_facts_unknown_or_items_retained');self.assertEqual(self.calls,[])
        row.update(entry=2136,stackCount=8);self.arlen['inventory']['manaDrinkCount']=8
        self.gift();self.assertEqual(self.calls[1][2]['itemCount'],6)

    def test_old_absent_stack_fact_is_unknown_and_present_signed_sentinel_is_honored(self):
        carried(self.mira,2136,6);self.arlen['inventory']['manaDrinkCount']=8
        self.arlen['inventory']['inventoryBags'][0]['slots'][0].update(entry=2136,stackCount=8,metadataKnown=True,itemGuid='14')
        self.metadata[2136]['rawTemplateFacts']={}
        self.assertEqual(self.turn(),'cleanup_facts_unknown_or_items_retained');self.assertEqual(self.calls,[])
        self.metadata[2136]['rawTemplateFacts']['maxStackCount']=0xFFFFFFFF
        self.gift();self.assertEqual(self.calls[-1][2]['itemCount'],6)

    def test_same_lua_threshold_and_observed_capacity_supply_bag_pressure_without_actions(self):
        self.arlen['inventory']['manaDrinkCount']=8
        row=self.arlen['inventory']['inventoryBags'][0]['slots'][0]
        row.update(entry=2136,stackCount=8,metadataKnown=True,itemGuid='14')
        pressure=lambda:supply.supply_space_pressure(self.rpc,self.observations,bridge=self.bridge)
        self.assertIs(pressure()['8086'],False)
        row.update(entry=117)
        self.assertIs(pressure()['8086'],True)
        self.source=self.source.replace('peer_reorder_threshold=12','peer_reorder_threshold=5');self.generation+=1
        self.assertNotIn('8086',pressure())
        self.source='return {}';self.generation+=1
        self.assertEqual(pressure(),{});self.assertEqual(self.calls,[])

    def test_empty_sparse_interaction_owner_is_not_a_gameplay_off_state(self):
        self.mira['actions']['interactionOwner']='';self.arlen['actions']['interactionOwner']=''
        carried(self.mira,2136,8);self.gift()

    def test_duplicate_created_entry_uses_highest_observed_rank_independent_of_spellbook_order(self):
        self.toolkit['spells'].insert(0,dict(familyId=5504,createdItemEntry=2136,rank=9,spellId=123456))
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[0][2]['spellId'],123456)

    def test_best_rank_cost_and_matching_resource_wait_at_exact_boundary(self):
        self.toolkit['spells'][0].update(flatCost=20)
        self.toolkit['spells'][1].update(flatCost=2,manaPercent=20,mechanics=dict(costPerLevel=1))
        self.mira['world']['self'].update(power=41,baseManaKnown=True,baseMana=100)
        # One mana short of the best rank: wait for it, never conjure a lower water.
        self.assertEqual(self.turn(),'waiting_for_mana_to_conjure');self.assertEqual(self.calls,[])
        self.mira['world']['self']['power']=42
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)
        self.mira['world']['self']['powerType']=1;self.calls.clear()
        self.assertEqual(self.turn(),'waiting_for_mana_to_conjure');self.assertEqual(self.calls,[])

    def lower_water(self,view,entry,count):
        view['inventory']['manaDrinkCount']=count;bag=view['inventory']['inventoryBags'][0]
        bag['slots'][0].update(entry=entry,stackCount=count,metadataKnown=True,itemGuid='31')
        bag['slotCount']=2;bag['slots'].append(dict(bag=0,slot=1))

    def test_unanswered_higher_rank_template_waits_instead_of_conjuring_a_lower_water(self):
        # DMW 15 Dec: right after a client restart the item lookup had answered
        # only the low entries, and the mage conjured rank 4 at full mana.
        self.metadata[2136]=dict(itemId=2136,pending=True,reason='item_query_rate_limited')
        state={};self.assertEqual(self.turn(state),'waiting_for_water_rank_metadata');self.assertEqual(self.calls,[])
        self.assertEqual(self.turn(state,now=60999),'waiting_for_water_rank_metadata');self.assertEqual(self.calls,[])
        self.metadata[2136]=dict(itemId=2136,available=True,requiredLevel=15,rawTemplateFacts=dict(maxStackCount=20))
        self.assertEqual(self.turn(state,now=65000),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)

    def test_unanswered_top_template_past_the_wait_never_makes_or_gives_lower_water(self):
        # Review 865: past 60 s the supply still makes and gives nothing lower;
        # the phase names the missing template. Mana full, bags empty.
        self.metadata[2136]=dict(itemId=2136,reason='server_item_query_unconfirmed')
        carried(self.mira,2288,8);self.mira['world']['self']['power']=100
        state={}
        for now in (1000,65000,200000):
            self.assertEqual(self.turn(state,now=now),
                'waiting_for_water_rank_metadata' if now<61000 else 'water_rank_metadata_unavailable')
        self.assertEqual(self.calls,[])
        memory=state['memory'];self.assertEqual(memory['phase'],'water_rank_metadata_unavailable')
        self.assertEqual(memory['missingTemplate'],dict(rank=3,spellId=5506,entry=2136))
        self.metadata[2136]=dict(itemId=2136,available=True,requiredLevel=15,rawTemplateFacts=dict(maxStackCount=20))
        self.assertEqual(self.turn(state,now=205000),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)
        self.assertNotIn('missingTemplate',state['memory'])

    def test_a_definite_server_absence_does_not_wait(self):
        self.metadata[2136]=dict(itemId=2136,reason='server_item_unavailable');self.calls.clear()
        self.mira['actions'].pop('lastSpellOperation',None)
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5505)

    def test_caster_holding_only_lower_water_receives_the_best_water(self):
        self.lower_water(self.arlen,2288,18);carried(self.mira,2136,8)
        self.gift();self.assertEqual((self.calls[1][2]['itemEntry'],self.calls[1][2]['itemCount']),(2136,8))

    def test_lower_water_is_not_given_to_a_caster_who_needs_the_best(self):
        self.lower_water(self.arlen,2288,18);carried(self.mira,2288,8)
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls,[(8087,'buddy-actions.create_item',dict(sessionId='aw-4',selfGuid='4',spellId=5506))])

    def test_mage_holding_only_lower_water_conjures_the_best_for_herself(self):
        self.arlen['inventory']['manaDrinkCount']=18;self.lower_water(self.mira,2288,18)
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)

    def test_caster_with_no_water_is_never_handed_lower_water(self):
        # Joel, 15 Dec: Mira hands over only the top water. Arlen has none;
        # Mira carries only lower water, so she conjures the best instead.
        carried(self.mira,2288,8)
        self.assertEqual(self.turn(),'conjure_requested')
        self.assertEqual(self.calls,[(8087,'buddy-actions.create_item',dict(sessionId='aw-4',selfGuid='4',spellId=5506))])

    def test_actual_action_position_is_used_instead_of_stale_world_self_pose(self):
        carried(self.mira,2136,8);self.mira['world']['self']['x']=500
        self.mira['actions']['position']=dict(known=True,mapKnown=True,mapId=34,x=0)
        self.arlen['world']['nearbyPlayers'][0]=dict(self.mira['world']['self'],x=0)
        self.gift()

    def test_mage_needs_room_and_pending_native_conjure_is_not_repeated(self):
        self.mira['inventory']['manaDrinkCount']=0
        self.mira['inventory']['inventoryBags'][0]['slots'][0].update(entry=117,stackCount=3,metadataKnown=True,itemGuid='11')
        state={};self.assertEqual(self.turn(state),'cleanup_facts_unknown_or_items_retained')
        # A partial lower stack is no reason to conjure that lower water.
        self.mira['inventory']['inventoryBags'][0]['slots'][0].update(entry=2288,stackCount=5)
        self.assertEqual(self.turn(),'cleanup_facts_unknown_or_items_retained');self.assertEqual(self.calls,[])
        self.mira['inventory']['inventoryBags'][0]['slots'][0].update(entry=2136,stackCount=5)
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)
        self.calls.clear();self.mira['actions']['lastSpellOperation']=dict(capability='create_item',phase='waiting_created_item')
        self.assertEqual(self.turn(),'conjure_pending');self.assertEqual(self.calls,[])

    def rejected_create_rpc(self, changes=None, *, response_id=1, code=-32000, request_method=None, data_override=...):
        ordinary=self.rpc
        def call(port,method,params):
            if method!='buddy-actions.create_item':return ordinary(port,method,params)
            self.calls.append((port,method,params))
            data=dict(module='buddy-actions',method='create_item',grpc_status='FailedPrecondition',
                      grpc_message='stationary caster required')
            if changes:data.update(changes)
            if data_override is not ...:data=data_override
            client=supply.runtime.RPC(f'http://127.0.0.1:{port}/rpc')
            response=io.BytesIO(json.dumps(dict(jsonrpc='2.0',id=response_id,error=dict(
                code=code,message='native rejection',data=data))).encode())
            with patch.object(client.opener,'open',return_value=response):
                return client.call(request_method or method,params)
        return call

    def rejected_gift_rpc(self, changes=None, *, code=-32000, response_id=1, wrong_method=False):
        ordinary=self.rpc
        def call(port,method,params):
            if method!='buddy-trade.water_gift' or port!=supply.MIRA:return ordinary(port,method,params)
            self.calls.append((port,method,copy.deepcopy(params)))
            data=dict(module='buddy-trade',method='water_gift',grpc_status='FailedPrecondition',
                grpc_message='party gift recipient outside observed trade range')
            if changes:data.update(changes)
            client=supply.runtime.RPC(f'http://127.0.0.1:{port}/rpc')
            response=io.BytesIO(json.dumps(dict(jsonrpc='2.0',id=response_id,error=dict(
                code=code,message='native rejection',data=data))).encode())
            with patch.object(client.opener,'open',return_value=response):
                return client.call('buddy-trade.cancel' if wrong_method else method,params)
        return call

    def test_exact_gift_preflight_rejection_replans_same_stack_after_fresh_arm(self):
        carried(self.mira,2136,8);state={};saved=[]
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.rpc=self.rejected_gift_rpc()
        self.assertEqual(self.turn(state,persist=lambda v:saved.append(copy.deepcopy(v))),'water_supply_not_dispatched')
        rejected=copy.deepcopy(state['last']);original=copy.deepcopy(state['memory']['pending'])
        self.assertEqual(rejected['outcome'],'not_dispatched')
        self.assertEqual(rejected['reason'],'water_gift_admission_rejected')
        self.assertEqual(saved[0]['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(self.turn(state,now=1001),'water_gift_admission_rejected')
        self.assertNotIn('pending',state['memory']);self.assertFalse(state['memory'].get('unresolvedGifts'))
        self.assertEqual(state['memory']['lastGiftNoWrite']['pending'],original)
        self.__dict__.pop('rpc',None)
        self.arlen['trade'].update(phase='IDLE',waterGiftArmed=False,partnerGuid='0',revision='4')
        self.turn(state,now=4000)
        self.assertEqual(len([c for c in self.calls if c[0]==8087 and c[1]=='buddy-trade.water_gift']),1)
        self.assertEqual(self.turn(state,now=5001),'recipient_water_reservation_requested')
        self.assertEqual(self.turn(state,now=5002),'water_gift_offer_requested')
        self.assertEqual(state['memory']['pending']['itemGuid'],original['itemGuid'])
        self.assertNotEqual(state['last']['id'],rejected['id'])

    def test_every_exact_public_gift_preflight_has_same_request_no_write_provenance(self):
        for status,messages in supply._GIFT_PREFLIGHT.items():
            for message in messages:
                with self.subTest(status=status,message=message):
                    self.__dict__.pop('rpc',None);self.setUp();carried(self.mira,2136,8);state={}
                    self.turn(state);self.rpc=self.rejected_gift_rpc(dict(grpc_status=status,grpc_message=message))
                    self.assertEqual(self.turn(state),'water_supply_not_dispatched')
                    self.assertEqual(state['last']['outcome'],'not_dispatched')
                    self.assertEqual(state['last']['rejection']['grpc_message'],message)

    def test_gift_refusal_not_durable_keeps_original_unknown(self):
        carried(self.mira,2136,8);state={};self.turn(state);self.rpc=self.rejected_gift_rpc();saved=[]
        def persist(value):
            saved.append(copy.deepcopy(value));return len(saved)<2
        self.assertEqual(self.turn(state,persist=persist),'water_supply_persistence_unconfirmed')
        self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(saved[0]['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(saved[1]['last']['outcome'],'not_dispatched')

    def test_gift_error_provenance_and_original_invalid_argument_remain_unknown(self):
        cases=[dict(changes=dict(module='buddy-actions')),dict(changes=dict(method='cancel')),
            dict(changes=dict(grpc_status='Unknown')),dict(changes=dict(grpc_status=[])),
            dict(changes=dict(grpc_message={})),dict(changes=dict(grpc_message=[])),
            dict(changes=dict(grpc_message='stationary caster required')),dict(code=7),dict(response_id=2),
            dict(wrong_method=True),dict(changes=dict(grpc_status='InvalidArgument',
                grpc_message='Mira needs an exact carried stack and approved recipient'))]
        for options in cases:
            with self.subTest(options=options):
                self.__dict__.pop('rpc',None);self.setUp();carried(self.mira,2136,8);state={}
                self.turn(state);self.rpc=self.rejected_gift_rpc(**options)
                self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
                original=copy.deepcopy(state['memory']['pending']);last=copy.deepcopy(state['last'])
                self.turn(state,now=30000)
                self.assertEqual(state['memory']['pending'],original);self.assertEqual(state['last'],last)
                self.assertEqual(last['outcome'],'transport_unconfirmed')

    def native_never_written_gift(self):
        carried(self.mira,2136,8);ordinary=self.rpc
        def call(port,method,params):
            if port!=8087 or method!='buddy-trade.water_gift':return ordinary(port,method,params)
            self.calls.append((port,method,copy.deepcopy(params)))
            self.mira['trade'].update(phase='REQUESTED',partnerGuid='1',waterGiftArmed=False,
                revision='3',reason='party_gift_not_dispatched')
            return copy.deepcopy(self.mira['trade']) # real proto3 zero counters omitted
        self.rpc=call;state=self.gift();return state

    def terminal_native_reservation(self):
        self.mira['trade'].update(phase='IDLE',reason='party_gift_reservation_canceled',
            revision='4',partnerGuid='0',waterGiftArmed=False)

    def test_native_retry_stays_pending_until_exact_never_written_terminal_then_replans(self):
        state=self.native_never_written_gift();original=copy.deepcopy(state['memory']['pending'])
        self.assertEqual(state['last']['result']['transportWrites'],'0')
        self.assertEqual(original['offerTransportWrites'],'0')
        self.assertEqual(self.turn(state,now=2000),'awaiting_peer_trade')
        self.assertEqual(state['memory']['pending'],original)
        self.terminal_native_reservation()
        state=json.loads(json.dumps(state))
        self.assertEqual(self.turn(state,now=22000),'water_gift_not_dispatched')
        self.assertNotIn('pending',state['memory']);self.assertFalse(state['memory'].get('unresolvedGifts'))
        self.assertEqual(state['memory']['lastGiftNoWrite']['pending'],original)
        self.__dict__.pop('rpc',None)
        self.arlen['trade'].update(phase='IDLE',waterGiftArmed=False,partnerGuid='0',revision='4')
        self.assertEqual(self.turn(state,now=26000),'recipient_water_reservation_requested')
        self.assertEqual(self.turn(state,now=26001),'water_gift_offer_requested')
        self.assertEqual(state['memory']['pending']['itemGuid'],original['itemGuid'])

    def test_idle_or_counter_or_foreign_or_unknown_never_retires_offered_custody(self):
        cases=('reason','write','complete','malformed counter','old revision','foreign partner','armed',
            'own offer','foreign reply','wrong action','unknown','entered reply','partial reply','no counter schema')
        for case in cases:
            with self.subTest(case=case):
                self.__dict__.pop('rpc',None);self.setUp()
                if case=='no counter schema':
                    catalog=self.catalog
                    def no_counters(port):
                        c=catalog(port);c['messages']['TradeState']['fields']=[f for f in c['messages']['TradeState']['fields'] if f['name'] not in ('transportWrites','completedTrades')];return c
                    self.catalog=no_counters
                state=self.native_never_written_gift();self.terminal_native_reservation()
                if case=='reason':self.mira['trade']['reason']='ordinary_idle'
                if case=='write':self.mira['trade']['transportWrites']='1'
                if case=='complete':self.mira['trade']['completedTrades']='1'
                if case=='malformed counter':self.mira['trade']['transportWrites']='invalid'
                if case=='old revision':self.mira['trade']['revision']='3'
                if case=='foreign partner':self.mira['trade']['partnerGuid']='8'
                if case=='armed':self.mira['trade']['waterGiftArmed']=True
                if case=='own offer':self.mira['trade']['ownRequestedItems']=[dict(entry=2136,count=8)]
                if case=='foreign reply':state['last']['result']['sessionId']='foreign'
                if case=='wrong action':state['last']['id']='different'
                if case=='unknown':state['last']['outcome']='transport_unconfirmed'
                if case=='entered reply':state['last']['result']['transportWrites']='1'
                if case=='partial reply':state['last']['result']['reason']='transport_unconfirmed_no_retry'
                original=copy.deepcopy(state['memory']['pending'])
                self.turn(state,now=22000)
                self.assertEqual(state['memory']['pending'],original)
                self.assertNotIn('lastGiftNoWrite',state['memory'])
                if case=='no counter schema':self.__dict__.pop('catalog',None)

    def test_gift_counter_distinguishes_item_queries_from_an_entered_gift(self):
        for case in ('item queries', 'another gift write', 'missing current', 'changed reply', 'saturated'):
            with self.subTest(case=case):
                self.__dict__.pop('rpc',None);self.setUp()
                count='18446744073709551615' if case=='saturated' else '0'
                self.mira['trade']['giftTransportWrites']=count
                state=self.native_never_written_gift()
                original=copy.deepcopy(state['memory']['pending'])
                self.assertEqual(original['offerGiftWrites'],count)
                self.terminal_native_reservation()
                self.mira['trade']['transportWrites']='5'
                if case=='another gift write': self.mira['trade']['giftTransportWrites']='1'
                if case=='missing current': del self.mira['trade']['giftTransportWrites']
                if case=='changed reply': state['last']['result']['giftTransportWrites']='1'
                phase=self.turn(state,now=22000)
                if case=='item queries':
                    self.assertEqual(phase,'water_gift_not_dispatched')
                    self.assertEqual(state['memory']['lastGiftNoWrite']['pending'],original)
                else:
                    self.assertEqual(state['memory']['pending'],original)
                    self.assertNotIn('lastGiftNoWrite',state['memory'])

    def test_present_invalid_gift_baseline_never_inherits_legacy_aggregate_proof(self):
        for value in ('invalid', '18446744073709551616', False):
            with self.subTest(value=value):
                self.__dict__.pop('rpc',None);self.setUp()
                self.mira['trade']['giftTransportWrites']=value
                state=self.native_never_written_gift()
                original=copy.deepcopy(state['memory']['pending'])
                self.terminal_native_reservation()
                state=json.loads(json.dumps(state))
                self.turn(state,now=22000)
                self.assertEqual(state['memory']['pending'],original)
                self.assertNotIn('lastGiftNoWrite',state['memory'])

    def test_accepted_unfinished_gift_survives_body_replacement_as_unresolved(self):
        state=self.native_never_written_gift();original=copy.deepcopy(state['memory']['pending']);last=copy.deepcopy(state['last'])
        for name in ('actions','trade','inventory','party'):self.mira[name]['sessionId']='replacement'
        self.toolkit['sessionId']='replacement'
        original_rpc=self.rpc
        def current_rpc(port,method,params):
            result=original_rpc(port,method,params)
            if port==8087 and method in ('session.policy_source','session.attach','buddy-trade.lookup_items'):result['sessionId']='replacement'
            return result
        self.rpc=current_rpc
        self.assertEqual(self.turn(state),'previous_body_replaced_unknown_retained')
        self.assertNotIn('pending',state['memory'])
        self.assertEqual(state['memory']['unresolvedGifts'][0]['pending'],original)
        self.assertEqual(state['memory']['unresolvedGifts'][0]['last'],last)

    def test_create_refusal_keeps_same_id_durable_reason_and_cooldown_without_replay(self):
        self.rpc=self.rejected_create_rpc();state={};saved=[]
        persist=lambda value:saved.append(copy.deepcopy(value))
        self.assertEqual(self.turn(state,persist=persist),'water_supply_not_dispatched')
        first=state['last']['id']
        self.assertEqual(saved[0]['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(saved[-1]['last'],dict(id=first,outcome='not_dispatched',
            reason='create_item_failed_precondition',rejection=dict(module='buddy-actions',method='create_item',
            grpc_status='FailedPrecondition',grpc_message='stationary caster required')))
        self.assertEqual(self.turn(state,now=1001),'create_item_failed_precondition')
        self.assertNotIn('pending',state['memory'])
        for now in (1002,2000,5000):self.turn(state,now=now)
        self.assertEqual(len(self.calls),1)
        self.assertEqual(self.turn(state,now=5001),'water_supply_not_dispatched')
        self.assertNotEqual(state['last']['id'],first)
        self.turn(state,now=5002);self.turn(state,now=9001)
        self.assertEqual(len(self.calls),2)

    def test_only_exact_create_precondition_provenance_can_settle_unknown(self):
        for options in (dict(changes=dict(module='buddy-world')),dict(changes=dict(method='cast')),
                        dict(changes=dict(grpc_status='Internal')),dict(changes=dict(grpc_message=None)),
                        dict(code=9),dict(response_id=2),dict(request_method='buddy-actions.cast'),
                        dict(data_override=None),dict(data_override=[]),dict(data_override='FailedPrecondition')):
            with self.subTest(options=options):
                ordinary=self.rpc;self.rpc=self.rejected_create_rpc(**options)
                state={}
                self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
                self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
                self.turn(state,now=50000)
                self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
                self.rpc=ordinary

    def test_standalone_worker_preserves_create_refusal_but_keeps_read_error_handling(self):
        loader=importlib.machinery.SourceFileLoader('supply_worker_refusal_test',str(self.root/'dev/party-mana'))
        spec=importlib.util.spec_from_loader(loader.name,loader)
        worker=importlib.util.module_from_spec(spec);loader.exec_module(worker)
        bound=self.rejected_create_rpc()
        class Client:
            def __init__(self,port):self.port=port
            def call(self,method,params,timeout):return bound(self.port,method,params)
        worker._RPC_CLIENTS={port:Client(port) for port in self.observations}
        state={}
        self.assertEqual(supply.maintain_supply(worker.rpc,self.observations,state,
            bridge=self.bridge,now_ms=1000),'water_supply_not_dispatched')
        self.assertEqual(state['last']['rejection']['grpc_status'],'FailedPrecondition')
        self.assertEqual(len(self.calls),1)
        error=supply.runtime.RPCRejected('buddy-world.snapshot','http://127.0.0.1:8087/rpc',1,
            -32000,'read unavailable',dict(module='buddy-world',method='snapshot'))
        with patch.object(worker._RPC_CLIENTS[8087],'call',side_effect=error):
            with self.assertRaises(worker.RPCError):worker.rpc(8087,'buddy-world.snapshot')
            self.assertIsNone(worker.observe(8087))

    def test_error_text_alone_and_refusal_persistence_failure_remain_unknown(self):
        ordinary=self.rpc
        def text_error(port,method,params):
            if method=='buddy-actions.create_item':
                raise supply.runtime.Error('rpc_rejected(-32000): FailedPrecondition create_item')
            return ordinary(port,method,params)
        self.rpc=text_error;state={}
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
        self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
        self.rpc=ordinary;self.rpc=self.rejected_create_rpc();state={};saved=[]
        def persist(value):
            if value.get('last',{}).get('outcome')=='not_dispatched':raise OSError('disk failed')
            saved.append(copy.deepcopy(value))
        self.assertEqual(self.turn(state,persist=persist),'water_supply_persistence_unconfirmed')
        self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(saved[-1]['last']['outcome'],'transport_unconfirmed')
        self.assertEqual(self.turn(state,now=50000),'conjure_outcome_unconfirmed')
        self.assertEqual(len(self.calls),1)

    def test_conjure_unknown_survives_same_body_policy_tuning_without_replay(self):
        state={};self.fail_method='buddy-actions.create_item'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed');self.assertEqual(len(self.calls),1)
        self.source=self.source.replace('poll_ms=4000','poll_ms=0');self.generation+=1
        self.assertEqual(self.turn(state,now=50000),'conjure_outcome_unconfirmed');self.assertEqual(len(self.calls),1)
        self.mira['actions']['lastSpellOperation']=dict(capability='create_item',spellId=5506,phase='confirmed_item',
            createdItemEntry=2136,baselineInventoryRevision='5',observedInventoryRevision='6',serverCastGo=True,
            effectObserved=True,inventoryConfirmed=True,itemPushObserved=True)
        self.assertEqual(self.turn(state,now=60000),'conjure_outcome_unconfirmed');self.assertIn('pending',state['memory'])

    def test_unsettled_conjure_stops_blocking_supply_and_is_never_replayed(self):
        # Live: the mage was teleported mid-conjure and then buffed, so the
        # operation record the reservation waited on was gone. Supply sat in
        # conjure_pending for twenty minutes.
        state={};self.fail_method='buddy-actions.create_item'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed');self.assertEqual(len(self.calls),1)
        self.fail_method=None
        self.mira['actions']['lastSpellOperation']=dict(capability='buff',spellId=10156,phase='server_rejected_no_replay')
        self.assertEqual(self.turn(state,now=50000),'conjure_outcome_unconfirmed')
        self.assertEqual(self.turn(state,now=70000),'conjure_outcome_unconfirmed');self.assertIn('pending',state['memory'])
        self.assertEqual(self.turn(state,now=80000),'conjure_unsettled_retained_deciding_again')
        self.assertNotIn('pending',state['memory']);self.assertEqual(len(self.calls),1)
        kept=state['memory']['unresolvedConjures']
        self.assertEqual((len(kept),kept[0]['uncertain'],kept[0]['pending']['actionId']),(1,True,'1'))
        # The next turn decides from the bags and presses a new conjure of its own.
        self.turn(state,now=90000)
        self.assertEqual(len(self.calls),2);self.assertEqual(self.calls[-1][1],'buddy-actions.create_item')
        self.assertNotEqual(state['memory']['pending']['actionId'],'1')

    def test_creation_effect_requires_correlated_receipt_and_fresh_matching_inventory_baseline(self):
        state={};self.assertEqual(self.turn(state),'conjure_requested')
        old=dict(capability='create_item',spellId=5506,phase='confirmed_item',createdItemEntry=2136,
            baselineInventoryRevision='4',observedInventoryRevision='5',serverCastGo=True,
            effectObserved=True,inventoryConfirmed=True,itemPushObserved=True)
        self.mira['actions']['lastSpellOperation']=old
        self.assertEqual(self.turn(state),'conjure_pending');self.assertEqual(len(self.calls),1)
        self.mira['actions']['lastSpellOperation']=dict(old,baselineInventoryRevision='5',observedInventoryRevision='6')
        self.assertEqual(self.turn(state),'observed_created_water');self.assertNotIn('pending',state['memory'])

    def test_definitive_correlated_server_rejection_retires_attempt_but_unknown_native_creation_does_not_replay(self):
        state={};self.assertEqual(self.turn(state),'conjure_requested')
        self.mira['actions']['lastSpellOperation']=dict(capability='create_item',spellId=5506,
            createdItemEntry=2136,baselineInventoryRevision='5',phase='server_rejected_no_replay')
        self.assertEqual(self.turn(state),'creation_server_rejected');self.assertNotIn('pending',state['memory'])
        self.assertEqual(self.turn(state,now=4999),'creation_server_rejected');self.assertEqual(len(self.calls),1)
        self.assertEqual(self.turn(state,now=5000),'conjure_requested');self.assertEqual(len(self.calls),2)
        self.mira['actions']['lastSpellOperation']['phase']='outcome_unconfirmed_no_retry';self.calls.clear()
        self.assertEqual(self.turn({}),'conjure_outcome_unconfirmed');self.assertEqual(self.calls,[])

    def unknown_donor(self):
        carried(self.mira,2136,8);state={}
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.fail_method='buddy-trade.water_gift'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
        self.assertEqual(state['memory']['pending']['stage'],'offered')
        return state

    def test_distinct_same_peer_completion_never_resolves_original_unknown(self):
        state=self.unknown_donor();original=copy.deepcopy(state['memory']['pending'])
        for view,partner in ((self.mira,'1'),(self.arlen,'4')):
            view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1')
        self.mira['trade']['ownRequestedItems']=[dict(itemGuid=str(0x4000000000000042),entry=8079,count=10,metadataKnown=True)]
        self.arlen['trade']['partnerItems']=[dict(entry=8079,count=10,metadataKnown=True)]
        self.assertEqual(self.turn(state),'water_gift_outcome_unconfirmed')
        self.assertEqual(state['memory']['pending'],original)
        self.assertEqual(len(self.calls),2)

    def test_explicit_distinct_intent_preserves_unknown_and_excludes_original_stack(self):
        state=self.unknown_donor();original=copy.deepcopy(state['memory']['pending']);unknown=copy.deepcopy(state['last'])
        self.fail_method=None
        for v in (self.mira,self.arlen):v['trade'].update(phase='IDLE',waterGiftArmed=False)
        new=copy.deepcopy(self.mira['world']['backpack'][0]);new.update(slot=9,itemGuid=str(0x4000000000000042))
        self.mira['world']['backpack'].append(new)
        state['request']=dict(id='independent-restock',sessionId='aw-4',groupGuid='77',recipientGuids=['1'],supersedesActionId=original['actionId'])
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        tombstone=copy.deepcopy(state['memory']['unresolvedGifts'][0])
        self.assertEqual(tombstone['pending'],original);self.assertEqual(tombstone['last'],unknown)
        self.assertEqual(tombstone['reason'],'explicit_new_intent_original_unknown')
        self.assertNotEqual(state['memory']['pending']['itemGuid'],original['itemGuid'])
        # Export/import is the real host's persisted JSON path; no private state reset.
        state=json.loads(json.dumps(state))
        self.assertEqual(self.turn(state),'water_gift_offer_requested')
        self.assertEqual(self.calls[-1][2]['expectedItemGuid'],new['itemGuid'])
        for view,partner in ((self.mira,'1'),(self.arlen,'4')):
            view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1')
        self.correlate_completed_gift(state)
        self.assertEqual(self.turn(state),'server_confirmed_peer_trade')
        self.assertEqual(state['memory']['unresolvedGifts'][0],tombstone)
        self.assertEqual(state['memory']['completedRequestId'],'independent-restock')

    def test_replaced_body_retains_offered_unknown_and_holds_at_retention_cap(self):
        for who in ('mage','recipient','full'):
            with self.subTest(who=who):
                self.__dict__.pop('rpc',None) # Each synthetic body uses its own original transport.
                self.setUp();state=self.unknown_donor();original=copy.deepcopy(state['memory']['pending']);last=copy.deepcopy(state['last'])
                replaced=self.mira if who=='mage' else self.arlen
                for name in ('actions','inventory','party','trade'):replaced[name]['sessionId']='new-body'
                if who=='mage':
                    self.toolkit['sessionId']='new-body'
                    base_rpc=self.rpc
                    def current_rpc(port,method,params):
                        result=base_rpc(port,method,params)
                        if port==8087 and method in ('session.policy_source','session.attach','buddy-trade.lookup_items'):
                            result['sessionId']='new-body'
                        return result
                    self.rpc=current_rpc
                if who=='full':state['memory']['unresolvedGifts']=[dict(pending=copy.deepcopy(original),last=copy.deepcopy(last)) for _ in range(16)]
                phase=self.turn(state)
                if who=='full':
                    self.assertEqual(phase,'unresolved_supply_retention_full');self.assertEqual(state['memory']['pending'],original)
                    self.assertEqual(len(state['memory']['unresolvedGifts']),16)
                else:
                    self.assertEqual(phase,'previous_body_replaced_unknown_retained');self.assertNotIn('pending',state['memory'])
                    retained=state['memory']['unresolvedGifts'][0]
                    self.assertEqual(retained,dict(pending=original,last=last,reason='previous_body_replaced_original_unknown'))
                    state=json.loads(json.dumps(state))
                    for _ in range(2):self.turn(state)
                    self.assertEqual(state['memory']['unresolvedGifts'][0],retained)
                self.assertEqual(len(self.calls),2)

    def test_supersession_requires_exact_unknown_current_idle_party(self):
        for fault in ('action','session','group','recipient','armed','active','original_not_unknown'):
            with self.subTest(fault=fault):
                self.setUp();state=self.unknown_donor();old=copy.deepcopy(state['memory']['pending'])
                for v in (self.mira,self.arlen):v['trade'].update(phase='IDLE',waterGiftArmed=False)
                state['request']=dict(id='new-explicit',sessionId='aw-4',groupGuid='77',recipientGuids=['1'],supersedesActionId=old['actionId'])
                if fault=='action':state['request']['supersedesActionId']='foreign'
                elif fault=='session':state['request']['sessionId']='old-body'
                elif fault=='group':state['request']['groupGuid']='other'
                elif fault=='recipient':state['request']['recipientGuids']=['999']
                elif fault=='armed':self.arlen['trade']['waterGiftArmed']=True
                elif fault=='active':self.mira['trade']['phase']='OPEN'
                elif fault=='original_not_unknown':state['last']['outcome']='rpc_result'
                self.turn(state)
                self.assertEqual(state['memory']['pending'],old)
                self.assertFalse(state['memory'].get('unresolvedGifts'))
                self.assertEqual(len(self.calls),2)

    def test_completed_gift_requires_exact_donor_and_receiver_items(self):
        for fault in ('guid','entry','count','missing','recipient','reply'):
            with self.subTest(fault=fault):
                self.setUp();carried(self.mira,2136,8);state=self.gift();old=copy.deepcopy(state['memory']['pending'])
                for view,partner in ((self.mira,'1'),(self.arlen,'4')):
                    view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1')
                self.correlate_completed_gift(state)
                if fault=='guid':self.mira['trade']['ownRequestedItems'][0]['itemGuid']=str(0x4000000000000042)
                elif fault=='entry':self.mira['trade']['ownRequestedItems'][0]['entry']=8079
                elif fault=='count':self.mira['trade']['ownRequestedItems'][0]['count']=12
                elif fault=='missing':self.mira['trade'].pop('ownRequestedItems')
                elif fault=='recipient':self.arlen['trade']['partnerItems'][0]['entry']=8079
                elif fault=='reply':state['last']['result']['sessionId']='other-body'
                self.assertEqual(self.turn(state),'awaiting_peer_trade')
                self.assertEqual(state['memory']['pending'],old)

    def test_completion_uses_native_transaction_not_brittle_whole_inventory_conservation(self):
        carried(self.mira,2136,8);state=self.gift()
        for view,partner in [(self.mira,'1'),(self.arlen,'4')]:
            view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1')
        self.arlen['inventory']['manaDrinkCount']=7 # One received drink already consumed.
        self.mira['inventory']['manaDrinkCount']=15 # Another stack was created/looted.
        self.correlate_completed_gift(state)
        self.assertEqual(self.turn(state,now=3000),'server_confirmed_peer_trade')
        self.assertNotIn('pending',state['memory']);self.assertEqual(len(self.calls),2)

    def test_missing_peer_observation_and_unknown_reservation_do_not_replay(self):
        carried(self.mira,2136,8);state={};self.fail_method='buddy-trade.water_gift'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed');self.assertEqual(len(self.calls),1)
        saved=self.observations.pop(8086)
        self.assertEqual(self.turn(state),'awaiting_recipient_observations');self.assertEqual(len(self.calls),1)
        self.observations[8086]=saved
        self.assertEqual(self.turn(state),'recipient_reservation_unconfirmed');self.assertEqual(len(self.calls),1)

    def test_unknown_receiver_arm_explicit_expiry_replans_without_donor_replay(self):
        carried(self.mira,2136,8);state={};self.fail_method='buddy-trade.water_gift'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
        original=copy.deepcopy(state['last'])
        self.arlen['trade'].update(phase='IDLE',reason='water_gift_reservation_expired',
            waterGiftArmed=False,revision='4')
        self.assertEqual(self.turn(state),'recipient_reservation_ended_before_offer')
        self.assertNotIn('pending',state['memory']);self.assertEqual(state['last'],original)
        self.assertEqual(state['memory']['lastReceiverExpiry'],dict(actionId=original['id'],
            outcome='transport_unconfirmed',recipientSession='aw-1',recipientGuid='1',revision='4',
            reason='water_gift_reservation_expired'))
        self.assertEqual(len(self.calls),1)
        retained=copy.deepcopy(state['memory']['lastReceiverExpiry'])
        self.fail_method=None
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.assertEqual([call[0] for call in self.calls],[8086,8086])
        self.assertEqual(state['memory']['lastReceiverExpiry'],retained)

    def test_unknown_receiver_expiry_cannot_retire_other_custody(self):
        for fault in ('reason','revision','armed','partner','body','session','action','offered','moving','junk'):
            with self.subTest(fault=fault):
                self.setUp();carried(self.mira,2136,8);state={};self.fail_method='buddy-trade.water_gift'
                self.turn(state)
                self.arlen['trade'].update(phase='IDLE',reason='water_gift_reservation_expired',
                    waterGiftArmed=False,revision='4')
                if fault=='reason':self.arlen['trade']['reason']='transport_unconfirmed'
                elif fault=='revision':self.arlen['trade']['revision']='2'
                elif fault=='armed':self.arlen['trade']['waterGiftArmed']=True
                elif fault=='partner':self.arlen['trade']['partnerGuid']='4'
                elif fault=='body':self.arlen['world']['self']['aliveKnown']=False
                elif fault=='session':self.arlen['inventory']['sessionId']='other'
                elif fault=='action':state['last']['id']='other-action'
                elif fault=='offered':state['memory']['pending']['stage']='offered'
                elif fault=='moving':self.arlen['actions']['moving']=True
                else:self.arlen['trade']['lastJunkDisposal']=dict(status='UNCONFIRMED_NO_RETRY')
                self.turn(state);self.assertIn('pending',state['memory']);self.assertEqual(len(self.calls),1)

    def test_unknown_receiver_original_error_survives_later_pending_decisions(self):
        for wrapped in (False,True):
            with self.subTest(wrapped=wrapped):
                self.setUp();carried(self.mira,2136,8);state={};original=self.rpc
                def failed(port,method,params):
                    if method=='buddy-trade.water_gift':
                        self.calls.append((port,method,copy.deepcopy(params)))
                        error=supply.runtime.RPCRejected(method,f'http://127.0.0.1:{port}/rpc','fake',-32000,
                            'synthetic receiver refusal',{})
                        if wrapped:
                            try:raise error
                            except supply.runtime.RPCRejected as cause:raise OSError('wrapped receiver failure') from cause
                        raise error
                    return original(port,method,params)
                self.rpc=failed
                self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
                retained=copy.deepcopy(state['last'])
                self.assertEqual(retained['rpcError']['code'],-32000)
                self.assertEqual(retained['outcome'],'transport_unconfirmed')
                self.assertEqual(self.turn(state),'recipient_reservation_unconfirmed')
                self.assertEqual(state['last'],retained)
                self.assertNotIn('error',state);self.assertEqual(len(self.calls),1)
                self.rpc=original

    def anonymous_receiver_arm(self):
        carried(self.mira,2136,8);self.arlen['trade']['revision']='0';state={}
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        for receipt in (state['last']['result'],self.arlen['trade']):
            receipt.pop('partnerGuid',None);receipt.update(phase='IDLE',waterGiftArmed=True,reason='waiting_for_water_gift_invitation')
        self.assertEqual(state['last']['result']['revision'],'1')
        return state

    def test_native_idle_anonymous_arm_then_offer_and_actual_completion(self):
        state=self.anonymous_receiver_arm()
        self.assertEqual(self.turn(state),'water_gift_offer_requested');self.assertEqual(len(self.calls),2)
        self.assertNotIn('partnerGuid',self.arlen['trade'])
        for view,partner in ((self.mira,'1'),(self.arlen,'4')):
            view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1')
        self.correlate_completed_gift(state)
        self.assertEqual(self.turn(state),'server_confirmed_peer_trade');self.assertNotIn('pending',state['memory'])

    def test_native_idle_anonymous_arm_expired_without_donor_replay(self):
        state=self.anonymous_receiver_arm();self.arlen['trade'].update(waterGiftArmed=False,revision='2')
        self.assertEqual(self.turn(state),'recipient_reservation_ended_before_offer');self.assertEqual(len(self.calls),1);self.assertNotIn('pending',state['memory'])

    def test_anonymous_arm_wrong_peer_changed_revision_unknown_or_body_blocks(self):
        for fault in ('wrong_peer','changed_revision','unknown','receipt_reason','peer_reason','body','count','source_revision'):
            self.setUp();state=self.anonymous_receiver_arm()
            if fault=='wrong_peer':self.arlen['trade']['partnerGuid']='8'
            elif fault=='changed_revision':self.arlen['trade']['revision']='2'
            elif fault=='unknown':state['last']['outcome']='transport_unconfirmed'
            elif fault=='receipt_reason':state['last']['result']['reason']='other'
            elif fault=='peer_reason':self.arlen['trade']['reason']='other'
            elif fault=='body':self.arlen['trade']['sessionId']='different'
            elif fault=='count':self.mira['world']['backpack'][0]['stackCount']=7
            else:self.mira['world']['backpackRevision']='6'
            self.turn(state);self.assertEqual(len(self.calls),1,fault);self.assertIn('pending',state['memory'],fault)

    def test_receiver_reservation_requires_new_exact_partner_receipt_and_current_body_before_offer(self):
        carried(self.mira,2136,8);state={}
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        receipt=lambda:state['last']['result']
        receipt()['partnerGuid']='8'
        self.assertEqual(self.turn(state),'recipient_reservation_unconfirmed')
        receipt()['partnerGuid']='4';receipt()['revision']='2'
        self.assertEqual(self.turn(state),'recipient_reservation_unconfirmed')
        receipt()['revision']='3';self.arlen['trade']['partnerGuid']='8'
        self.assertEqual(self.turn(state),'awaiting_recipient_reservation_observation')
        self.arlen['trade']['partnerGuid']='4';self.arlen['inventory']['sessionId']='old-body'
        self.assertEqual(self.turn(state),'awaiting_current_recipient_body')
        self.assertEqual(len(self.calls),1)
        self.arlen['inventory']['sessionId']='aw-1'
        self.assertEqual(self.turn(state),'water_gift_offer_requested');self.assertEqual(len(self.calls),2)

    def test_observed_finite_receiver_reservation_end_can_replan_before_any_donor_write(self):
        carried(self.mira,2136,8);state={}
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.arlen['trade'].update(waterGiftArmed=False,phase='IDLE',revision='4')
        self.assertEqual(self.turn(state),'recipient_reservation_ended_before_offer')
        self.assertEqual(len(self.calls),1);self.assertNotIn('pending',state['memory'])
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.assertEqual([call[0] for call in self.calls],[8086,8086]) # No donor item write was replayed.

    def test_structured_current_party_request_is_lua_owned_and_completes_once_from_actual_trade(self):
        carried(self.mira,2136,8);self.arlen['inventory']['manaDrinkCount']=16
        self.assertEqual(self.turn(),'water_stock_sufficient')
        state={'request':dict(id='owner-water-1',sessionId='aw-4',groupGuid='77',recipientGuids=['1'])}
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')
        self.assertEqual(self.turn(state),'water_gift_offer_requested')
        for view,partner in [(self.mira,'1'),(self.arlen,'4')]:
            view['trade'].update(phase='COMPLETE',partnerGuid=partner,lastServerStatus=8,completedTrades='1',waterGiftArmed=False)
        self.correlate_completed_gift(state)
        self.assertEqual(self.turn(state),'server_confirmed_peer_trade')
        self.assertEqual(state['memory']['completedRequestId'],'owner-water-1');self.assertNotIn('request',state['memory'])
        self.assertEqual(self.turn(state,now=5000),'water_stock_sufficient');self.assertEqual(len(self.calls),2)

    def test_structured_request_cannot_use_a_previous_party_or_preempt_uncertain_transfer(self):
        carried(self.mira,2136,8)
        state={'request':dict(id='old-party',sessionId='aw-4',groupGuid='old',recipientGuids=['1'])}
        self.assertEqual(self.turn(state),'requested_supply_body_or_party_changed');self.assertEqual(self.calls,[])
        state={};self.fail_method='buddy-trade.water_gift'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
        state['request']=dict(id='new-owner-request',sessionId='aw-4',groupGuid='77',recipientGuids=['8'])
        self.assertEqual(self.turn(state),'recipient_reservation_unconfirmed');self.assertEqual(len(self.calls),1)

    def test_same_session_lua_stock_and_recipient_tuning_is_the_actual_dispatch_choice(self):
        self.arlen['inventory']['manaDrinkCount']=16
        self.assertEqual(self.turn(),'water_stock_sufficient');self.assertEqual(self.calls,[])
        self.source=self.source.replace('stock_minimum=5','stock_minimum=30');self.generation+=1
        self.assertEqual(self.turn(),'conjure_requested');self.assertEqual(self.calls[-1][2]['spellId'],5506)
        self.calls.clear();self.mira['inventory']['manaDrinkCount']=18
        self.arlen['inventory']['manaDrinkCount']=1;self.nix['inventory']['manaDrinkCount']=2;carried(self.mira,2136,8)
        self.source=self.source.replace('stock_minimum=30','stock_minimum=5').replace('recipient_priority={}','recipient_priority={["8"]=100}');self.generation+=1
        state={};self.assertEqual(self.turn(state),'recipient_water_reservation_requested');self.assertEqual(self.calls[0][0],8402)

    def test_missing_installed_route_or_export_has_no_python_fallback(self):
        carried(self.mira,2136,8);self.gift_available=False
        self.assertEqual(self.turn(),'water_gift_capability_unavailable');self.assertEqual(self.calls,[])
        self.source='return {}';self.generation+=1;state={}
        self.assertEqual(self.turn(state),'water_supply_unavailable')
        self.assertIn('mana_supply_policy_export_unavailable',state['error']);self.assertEqual(self.calls,[])

    def test_preserved_legacy_installed_methods_with_unspecified_effect_keep_typed_exact_dispatch(self):
        original=self.catalog
        def legacy(port):
            catalog=original(port)
            for method in catalog['methods']:
                if method['name'].startswith('buddy-trade.'):method['effect']='unspecified'
            return catalog
        self.catalog=legacy;carried(self.mira,2136,8);self.gift()
        self.assertEqual([call[1] for call in self.calls],['buddy-trade.water_gift','buddy-trade.water_gift'])
        self.calls.clear();self.setUp();self.catalog=legacy;self.cleanup_fixture()
        self.assertEqual(self.turn(),'cleanup_requested');self.assertEqual(self.calls[-1][1],'buddy-trade.destroy_junk')

    def test_shared_disposal_selects_exact_lowest_value_source_then_requires_native_removal_before_supply(self):
        row=self.cleanup_fixture();state={}
        self.arlen['inventory']['inventoryBags'][1].update(slotCount=1,slots=[dict(bag=1,slot=0,entry=901,stackCount=1,
            itemGuid=str(0x4000000000000043),metadataKnown=True,enhancementsKnown=True)])
        self.metadata[901]=dict(self.metadata[900],itemId=901,sellPrice=20)
        self.assertEqual(self.turn(state),'cleanup_requested')
        self.assertEqual(self.calls,[(8086,'buddy-trade.destroy_junk',dict(sessionId='aw-1',revision='2',
            expectedItemGuid=row['itemGuid'],backpackRevision='5',backpackSlot=0))])
        self.assertEqual(state['memory']['pending']['source']['stackCount'],2)
        self.assertEqual(self.turn(state,now=90000),'awaiting_cleanup_effect');self.assertEqual(len(self.calls),1)
        self.arlen['trade'].update(revision='3',lastJunkDisposal=dict(itemGuid=row['itemGuid'],entry=900,count=2,
            backpackRevision='5',status='SERVER_SLOT_REMOVAL_CONFIRMED'))
        self.assertEqual(self.turn(state),'awaiting_cleanup_effect') # Receipt without fresh actual removal is insufficient.
        self.arlen['inventory']['inventoryBags'][0]['slots'][0]=dict(bag=0,slot=0)
        self.arlen['inventory']['inventoryRevision']='6'
        self.assertEqual(self.turn(state),'server_confirmed_cleanup')
        self.assertEqual(self.turn(state),'recipient_water_reservation_requested')

    def test_cleanup_never_replays_unknown_write_or_uses_new_request_to_replace_it(self):
        self.cleanup_fixture();state={};self.fail_method='buddy-trade.destroy_junk'
        self.assertEqual(self.turn(state),'water_supply_rpc_unconfirmed')
        state['request']=dict(id='other-water',sessionId='aw-4',groupGuid='77',recipientGuids=['8'])
        self.source+='\n--same-body policy tune';self.generation+=1
        self.assertEqual(self.turn(state,now=99999),'cleanup_outcome_unconfirmed');self.assertEqual(len(self.calls),1)

    def test_cleanup_retains_quest_enhanced_functional_and_unknown_templates_without_python_fallback(self):
        row=self.cleanup_fixture()
        for edit in ('quest','enhanced','functional','unknown'):
            with self.subTest(edit=edit):
                before=copy.deepcopy(self.arlen);meta=copy.deepcopy(self.metadata[900])
                if edit=='quest':
                    self.arlen['world']['selfQuestLog'][0]['questId']=20
                    self.arlen['journal']['entries']=[dict(questId=20,slot=0,logStateKnown=True,templateKnown=True,itemProtectionKnown=True,
                        targets=[dict(kind='ITEM',targetId=900)])]
                elif edit=='enhanced':self.arlen['inventory']['inventoryBags'][0]['slots'][0]['hasEnhancements']=True
                elif edit=='functional':self.metadata[900]['hasSpell']=True
                else:self.metadata[900].pop('rawTemplateFacts')
                self.assertEqual(self.turn(),'cleanup_facts_unknown_or_items_retained');self.assertEqual(self.calls,[])
                self.arlen.clear();self.arlen.update(before);self.metadata[900]=meta

    def test_cleanup_uses_advertised_request_identity_and_context_guards_when_installed(self):
        self.cleanup_fixture();original=self.catalog
        def catalog(port):
            value=original(port)
            value['messages']['Junk']['fields'] += [dict(name=name,kind=kind) for name,kind in
                [('requestId','string'),('expectedEquipmentRevision','uint64'),('expectedQuestLogRevision','uint64')]]
            return value
        self.catalog=catalog
        self.arlen['world'].update(selfEquipmentKnown=True,selfEquipmentRevision='9')
        self.arlen['inventory'].update(equipmentKnown=True,equipmentRevision='9')
        state={};self.assertEqual(self.turn(state),'cleanup_requested')
        params=self.calls[-1][2];self.assertEqual(params['expectedEquipmentRevision'],'9');self.assertEqual(params['expectedQuestLogRevision'],'7')
        self.assertEqual(params['requestId'],state['memory']['pending']['requestId'])

    def test_body_replacement_before_selected_cleanup_sends_no_packet(self):
        self.cleanup_fixture();self.replace_body=8086;state={}
        self.assertEqual(self.turn(state),'water_supply_unavailable');self.assertEqual(self.calls,[])

    def test_lua_cleanup_defers_to_real_channel_or_inventory_custody(self):
        self.cleanup_fixture();self.arlen['world']['self']['channelSpellId']=430
        self.assertEqual(self.turn(),'water_stock_sufficient');self.assertEqual(self.calls,[])
        self.arlen['world']['self']['channelSpellId']=0;self.arlen['inventory']['active']=True
        self.assertEqual(self.turn(),'water_stock_sufficient');self.assertEqual(self.calls,[])

    def test_stuck_mage_trade_does_not_stop_the_supply(self):
        # DMW 15 Dec 23:47: Mira's trade stayed CANCEL_SENT until a relog, the
        # supply reported mage_busy throughout and Arlen ran dry. A trade busy
        # past the wait leaves conjuring running and names the stuck trade.
        self.mira['trade'].update(phase='CANCEL_SENT',reason='server_closed_or_rejected_trade')
        state={}
        self.assertEqual(self.turn(state,now=1000),'mage_busy');self.assertEqual(self.calls,[])
        self.assertEqual(self.turn(state,now=56000),'mage_busy');self.assertEqual(self.calls,[])
        self.assertEqual(self.turn(state,now=62000),'conjure_requested')
        self.assertEqual([c[1] for c in self.calls],['buddy-actions.create_item'])
        # With no room to conjure, the phase names the trade instead of
        # starting a bag cleanup through the busy trade service.
        self.calls.clear();self.mira['actions'].pop('lastSpellOperation',None)
        state['memory'].pop('pending',None)
        for bag in self.mira['world']['inventoryBags']:bag['slotCount']=0;bag['slots']=[]
        out=self.turn(state,now=70000)
        self.assertEqual(out,'mage_trade_stuck');self.assertEqual(self.calls,[])
        # A settled trade gives again at once.
        self.mira['trade'].update(phase='IDLE',reason='party_gift_server_canceled',revision='9')
        self.setUp();carried(self.mira,2136,8);self.mira['trade'].update(reason='party_gift_server_canceled');state={}
        self.assertEqual(self.turn(state,now=80000),'recipient_water_reservation_requested')

    def test_existing_native_uncertain_disposal_is_not_overwritten_by_fresh_supply_memory(self):
        self.cleanup_fixture()
        self.arlen['trade']['lastJunkDisposal']=dict(status='TRANSPORT_UNCONFIRMED_NO_RETRY')
        self.assertEqual(self.turn(),'water_stock_sufficient');self.assertEqual(self.calls,[])
        self.mira['trade']['junkOperations']=[dict(status='UNCONFIRMED_NO_RETRY')]
        self.assertEqual(self.turn(),'mage_busy');self.assertEqual(self.calls,[])

    def test_source_change_during_evaluation_or_body_change_before_write_sends_nothing(self):
        actual=self.bridge;outer=self
        class Change:
            def evaluate(self,source,frame):
                value=actual.evaluate(source,frame);outer.source+='\n-- concurrently changed';outer.generation+=1;return value
        state={};self.assertEqual(self.turn(state,bridge=Change()),'water_supply_unavailable')
        self.assertIn('supply_policy_changed_before_dispatch',state['error']);self.assertEqual(self.calls,[])
        carried(self.mira,2136,8);self.replace_body=8086;state={}
        self.assertEqual(self.turn(state),'water_supply_unavailable');self.assertIn('supply_body_changed_before_dispatch',state['error'])
        self.assertEqual(self.calls,[])

    def test_full_current_encounter_bundle_exposes_same_supply_decision(self):
        self.source=subprocess.check_output(['python3','-B',str(self.root/'dev/encounter-bundle')],text=True)
        self.generation+=1;self.assertEqual(self.turn(),'conjure_requested')
        self.assertEqual(self.calls[-1][2]['spellId'],5506)

    def test_persistence_receives_detached_full_reservation_before_rpc_and_reply_after(self):
        carried(self.mira,2136,8);state={'callerFact':'preserve'};saved=[];original=self.rpc
        def save(value):
            saved.append(copy.deepcopy(value))
            value['callerFact']='writer-local-mutation'
        def rpc(port,method,params):
            if method=='buddy-trade.water_gift':
                self.assertEqual(saved[-1]['last']['outcome'],'transport_unconfirmed')
                self.assertEqual(saved[-1]['memory']['pending']['actionId'],saved[-1]['last']['id'])
            return original(port,method,params)
        self.rpc=rpc
        self.assertEqual(self.turn(state,persist=save),'recipient_water_reservation_requested')
        self.assertEqual([row['last']['outcome'] for row in saved],['transport_unconfirmed','rpc_result'])
        self.assertEqual(state['callerFact'],'preserve');self.assertEqual(len(self.calls),1)

    def test_actual_store_crash_after_native_write_reloads_unknown_and_never_replays(self):
        class Crash(BaseException):pass
        carried(self.mira,2136,8);original=self.rpc
        def crash(port,method,params):
            result=original(port,method,params)
            if method=='buddy-trade.water_gift':raise Crash()
            return result
        self.rpc=crash
        with tempfile.TemporaryDirectory() as folder:
            with supply.runtime.Store(Path(folder).resolve()) as store:
                with self.assertRaises(Crash):self.turn({},persist=store.save)
            with supply.runtime.Store(Path(folder).resolve()) as store:
                restored=store.load();self.rpc=original
                self.assertEqual(restored['last']['outcome'],'transport_unconfirmed')
                self.assertEqual(self.turn(restored,now=100,persist=store.save),'recipient_reservation_unconfirmed')
                self.assertEqual(len(self.calls),1)
                self.assertEqual(store.load()['memory']['pending'],restored['memory']['pending'])

    def test_persistence_failure_before_rpc_sends_zero_and_retains_reservation(self):
        carried(self.mira,2136,8);state={}
        def failed(_):raise OSError('store write failed')
        self.assertEqual(self.turn(state,persist=failed),'water_supply_persistence_unconfirmed')
        self.assertEqual(self.calls,[]);self.assertIn('pending',state['memory'])
        self.assertEqual(state['last']['outcome'],'not_dispatched')
        self.assertEqual(self.turn(state,persist=lambda value:None),'supply_reservation_not_persisted')
        self.assertNotIn('pending',state['memory'])
        self.assertEqual(self.calls,[])

    def test_reply_save_failure_keeps_only_durable_unknown_in_memory_and_store(self):
        carried(self.mira,2136,8);state={}
        with tempfile.TemporaryDirectory() as folder:
            with supply.runtime.Store(Path(folder).resolve()) as store:
                writes=[]
                def save(value):
                    writes.append(value['last']['outcome'])
                    if len(writes)==2:raise OSError('reply fsync failed')
                    store.save(value)
                self.assertEqual(self.turn(state,persist=save),'water_supply_persistence_unconfirmed')
                self.assertEqual(writes,['transport_unconfirmed','rpc_result'])
                self.assertEqual(state['last']['outcome'],'transport_unconfirmed')
                restored=store.load();self.assertEqual(restored['last']['outcome'],'transport_unconfirmed')
                self.assertEqual(self.turn(restored,persist=store.save),'recipient_reservation_unconfirmed')
                self.assertEqual(len(self.calls),1)

    def test_failed_native_reply_persists_unknown_outcome_without_replay(self):
        carried(self.mira,2136,8);self.fail_method='buddy-trade.water_gift'
        with tempfile.TemporaryDirectory() as folder:
            with supply.runtime.Store(Path(folder).resolve()) as store:
                self.assertEqual(self.turn({},persist=store.save),'water_supply_rpc_unconfirmed')
                restored=store.load();self.assertEqual(restored['phase'],'water_supply_rpc_unconfirmed')
                self.assertEqual(restored['last']['outcome'],'transport_unconfirmed')
                self.assertEqual(self.turn(restored,persist=store.save),'recipient_reservation_unconfirmed')
                self.assertEqual(len(self.calls),1)

    def test_observed_completion_is_not_committed_in_ram_if_its_save_fails(self):
        state={};self.assertEqual(self.turn(state),'conjure_requested')
        prior=copy.deepcopy(state['memory']['pending'])
        self.mira['actions']['lastSpellOperation']=dict(capability='create_item',spellId=5506,phase='confirmed_item',
            createdItemEntry=2136,baselineInventoryRevision='5',observedInventoryRevision='6',serverCastGo=True,
            effectObserved=True,inventoryConfirmed=True,itemPushObserved=True)
        def fail(_):return False
        self.assertEqual(self.turn(state,persist=fail),'water_supply_persistence_unconfirmed')
        self.assertEqual(state['memory']['pending'],prior);self.assertEqual(len(self.calls),1)

    def test_known_no_send_cleanup_settles_only_on_normal_read_after_durable_save(self):
        self.cleanup_fixture();state={}
        def fail(_):raise OSError('fsync failed')
        self.assertEqual(self.turn(state,persist=fail),'water_supply_persistence_unconfirmed')
        self.assertEqual(state['last']['outcome'],'not_dispatched');self.assertIn('pending',state['memory'])
        self.assertEqual(self.turn(state,persist=fail),'water_supply_persistence_unconfirmed')
        self.assertIn('pending',state['memory']);self.assertEqual(self.calls,[])
        self.assertEqual(self.turn(state,persist=lambda value:None),'supply_reservation_not_persisted')
        self.assertNotIn('pending',state['memory']);self.assertEqual(self.calls,[])
        self.assertEqual(self.turn(state,now=5000,persist=lambda value:None),'cleanup_requested')
        self.assertEqual(len(self.calls),1)

    def test_typed_owner_refusal_before_client_call_persists_no_send_without_inline_retry(self):
        carried(self.mira,2136,8);original=self.rpc
        def refused(port,method,params):
            if method=='buddy-trade.water_gift':raise supply.NotDispatched('owner_intent_superseded')
            return original(port,method,params)
        self.rpc=refused
        with tempfile.TemporaryDirectory() as folder:
            with supply.runtime.Store(Path(folder).resolve()) as store:
                state={};self.assertEqual(self.turn(state,persist=store.save),'water_supply_not_dispatched')
                self.assertEqual(store.load()['last']['outcome'],'not_dispatched');self.assertEqual(self.calls,[])
                self.assertEqual(self.turn(state,persist=store.save),'owner_intent_superseded')
                self.assertNotIn('pending',state['memory']);self.assertEqual(self.calls,[])

    def test_source_change_during_reservation_save_never_enters_selected_rpc(self):
        carried(self.mira,2136,8);saved=[]
        def save(value):
            saved.append(copy.deepcopy(value))
            if value.get('last',{}).get('outcome')=='transport_unconfirmed':
                self.source+='\n-- source replaced during fsync';self.generation+=1
        state={};self.assertEqual(self.turn(state,persist=save),'water_supply_unavailable')
        self.assertEqual(self.calls,[]);self.assertEqual(state['last']['outcome'],'not_dispatched')
        self.assertEqual(saved[-1]['last']['outcome'],'not_dispatched')

    def test_durable_poll_clock_regression_does_not_disable_fresh_supply(self):
        self.arlen['inventory']['manaDrinkCount']=16
        with tempfile.TemporaryDirectory() as folder:
            with supply.runtime.Store(Path(folder).resolve()) as store:
                self.assertEqual(self.turn({},now=100000,persist=store.save),'water_stock_sufficient')
                restored=store.load();self.arlen['inventory']['manaDrinkCount']=0
                self.assertEqual(self.turn(restored,now=100,persist=store.save),'conjure_requested')
                self.assertEqual(len(self.calls),1)


if __name__=='__main__':unittest.main()
