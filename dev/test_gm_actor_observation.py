"""Recovery names come from supported identity bindings, never World.PlayerState."""
import copy
import os
from pathlib import Path
import tempfile
import unittest

import gm_tasks as gm
from test_gm_task_observations import RPC, Store


class NativeGM(RPC):
    def call(self,method,params):
        if method=='session.describe':
            return dict(sessionId=self.status['sessionId'],characterGuid=self.status['selfGuid'])
        return super().call(method,params)


class GMActorObservationTests(unittest.TestCase):
    def setUp(self):
        self.folder=tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.rpc=NativeGM('96','aw-123')
        self.rpc.party=dict(sessionId='aw-123',group=dict(known=True,inGroup=False))
        self.member=RPC('1','aw-456')
        self.rpc.world['owner']=dict(self.member.world['self'],guid='3')
        self.goal=dict(id='name-binding',destination=dict(mapId=0,x=0,y=0,z=0),
            members=[dict(guid='1',name='Arlen'),dict(guid='3',name='Joel')])
        self.host=self.make_host('Evilglassik')

    def make_host(self,name=None):
        host=gm.Host(Store(self.folder.name),self.rpc,None,None,self.goal,
            gm.ROOT/'behaviors/gm-recovery.lua',gm.ROOT/'behaviors/gm-recovery-hold.lua',
            gm_guid='96',gm_name=name)
        host.member_rpcs={'1':self.member}
        return host

    def test_real_native_self_without_name_uses_explicit_character_binding(self):
        self.assertNotIn('name',self.rpc.world['self'])
        out=self.host.observe()
        self.assertEqual(out['gm']['name'],'Evilglassik')
        evidence=out['gm']['nameBinding']
        self.assertEqual((evidence['guid'],evidence['sessionId']),('96','aw-123'))
        self.assertEqual(evidence['source'],'configured_character_identity')
        self.assertIs(evidence['observedInWorld'],False)
        self.assertEqual(evidence['witnesses'],[])

    @unittest.skipUnless(os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY'),'compiled typed bridge not requested')
    def test_actual_name_absent_native_frame_passes_canonical_lua_admission(self):
        self.host.bridge=gm.task_bridge(os.environ['BUDDY_LUAPOLICY_TEST_BINARY'],gm.ROOT/'modules')
        self.assertEqual(self.host.admission(expected_session='aw-123'),dict(accepted=True))

    def test_supported_party_name_witness_is_cached_only_for_same_gm_body(self):
        self.host=self.make_host()
        self.member.party['revision']='17'
        self.member.party['group'].update(groupGuid='500',members=[dict(guid='96',name='Evilglassik')])
        out=self.host.observe()
        evidence=out['gm']['nameBinding']
        self.assertEqual(evidence['source'],'party_member')
        self.assertEqual(evidence['witnesses'],[dict(name='Evilglassik',observerGuid='1',
            observerSessionId='aw-456',groupGuid='500',partyRevision='17')])
        self.member.party['group']=dict(known=False)
        self.assertEqual(self.host.observe()['gm']['nameBinding'],evidence)
        self.rpc.status['sessionId']=self.rpc.party['sessionId']='aw-new'
        with self.assertRaisesRegex(ValueError,'another body'):self.host.observe()
        self.assertEqual(self.host.data['gmNameBinding'],evidence)

    def test_conflicting_observed_or_configured_names_preserve_pending_custody(self):
        self.host.observe()
        self.host.data['reservations']={'original':dict(outcome='unconfirmed')}
        before=copy.deepcopy(self.host.data)
        self.member.party['group']['members'].append(dict(guid='96',name='Different'))
        with self.assertRaisesRegex(ValueError,'conflict'):self.host.observe()
        self.assertEqual(self.host.data,before)
        self.member.party['group']['members'].pop()
        self.host.gm_name='Different'
        with self.assertRaisesRegex(ValueError,'conflict'):self.host.observe()
        self.assertEqual(self.host.data,before)

    def test_unknown_name_stays_unknown_without_unsupported_world_fields(self):
        self.host=self.make_host()
        self.rpc.world['self']['name']='InventedWorldName'
        self.rpc.world['nearbyPlayers']=[dict(guid='96',present=True,name='InventedWorldName')]
        out=self.host.observe()
        self.assertNotIn('name',out['gm'])
        self.assertNotIn('gmNameBinding',self.host.data)

    def test_invalid_configured_name_is_rejected(self):
        for name in ('','Evil .die','A',None):
            if name is None:continue
            with self.subTest(name=name),self.assertRaises(ValueError):
                gm.actor_config(dict(gmGuid='96',gmName=name))
        self.assertEqual(gm.actor_config(dict(gmGuid='96',gmName='Evilglassik'))['gmName'],'Evilglassik')


if __name__=='__main__':unittest.main()
