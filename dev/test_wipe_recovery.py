from pathlib import Path
import tempfile
import itertools
import unittest
from unittest.mock import Mock, patch
import wipe_recovery as m

class RecoveryTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(); self.addCleanup(self.temp.cleanup)
        self.r = m.Recovery.__new__(m.Recovery); self.r.folder = Path(self.temp.name)
        self.r.receipt = dict(id='test', steps={}); self.r.lease = None; self.r.origin_required = False
        self.pos = dict(mapId=230,x=10.,y=20.,z=30.)
        self.own = dict(guid='87',present=True,aliveKnown=True,alive=True,mapKnown=True,positionKnown=True,positionRevision='4',**self.pos)
        self.owner = dict(self.own,guid='3'); self.world = dict(self=self.own,owner=self.owner,visitRevision='7')
        self.actions = dict(sessionId='aw-10',selfGuid='87'); self.r.frame = Mock(return_value=(self.actions,self.world))

    def test_ghost_and_pending_cannot_replace_saved_point(self):
        self.r.anchor(); previous=(self.r.folder/'anchor.json').read_bytes()
        self.owner['alive']=False; self.owner.update(mapId=0,x=-7923.)
        with self.assertRaisesRegex(ValueError,'while Joel is alive'): self.r.anchor()
        self.assertEqual(previous,(self.r.folder/'anchor.json').read_bytes())
        self.owner['alive']=True; m.save(self.r.folder/'pending.json',dict(id='old'))
        with self.assertRaisesRegex(ValueError,'earlier recovery'): self.r.anchor()
        self.assertEqual(previous,(self.r.folder/'anchor.json').read_bytes())

    def test_saved_copy_is_body_and_visit_bound(self):
        self.r.anchor(); self.r.validate_anchor(); self.world['visitRevision']='8'
        with self.assertRaisesRegex(ValueError,'instance visit'): self.r.validate_anchor()

    def test_real_caster_origin_not_actions_estimate(self):
        self.r.anchor(); self.r.origin_required=True; self.r.guard(); self.own['x']+=20
        with self.assertRaisesRegex(ValueError,'physical origin'): self.r.guard()
        self.own['x'] = self.pos['x']
        self.actions['position'] = dict(self.pos, known=True, mapKnown=True, estimated=True, x=40.)
        with self.assertRaisesRegex(ValueError,'written movement'): self.r.guard()
        self.actions.pop('position')
        self.actions['motionUnconfirmed'] = True
        with self.assertRaisesRegex(ValueError,'movement must settle'): self.r.guard()

    def test_original_entered_or_returned_write_never_replayed(self):
        action=Mock(return_value=dict(written=True))
        self.assertEqual(self.r.once('cast',action),dict(written=True))
        self.assertEqual(self.r.once('cast',action),dict(written=True)); action.assert_called_once()
        self.r.receipt['steps']['unknown']=dict(phase='entered')
        with self.assertRaisesRegex(ValueError,'no repeated write'): self.r.once('unknown',action)
        action.assert_called_once()

    def test_real_native_whisper_variants_no_spoof(self):
        for receiver in ('0','3','87'):
            self.assertTrue(m.owner_whisper(dict(channel='WHISPER',senderGuid='3',receiverGuid=receiver)))
        for row in (dict(channel='PARTY',senderGuid='3',receiverGuid='87'),dict(channel='WHISPER',senderGuid='4',receiverGuid='87'),dict(channel='WHISPER',senderGuid='3',receiverGuid='4')):
            self.assertFalse(m.owner_whisper(row))

    def corpse_world(self):
        dead=dict(self.own,guid='4',alive=False)
        self.r.frame=Mock(return_value=(dict(self.actions,selfGuid='4',recovery=dict(deathEpoch='3')),dict(self=dead,visitRevision='2')))
        return dict(self=self.own,playerCorpses=[dict(guid='1736616',ownerGuid='4',present=True,mapKnown=True,mapId=230)])

    def test_reject_retired_or_ambiguous_corpse(self):
        w=self.corpse_world(); self.assertEqual(self.r.dead_target('4','Mira',w),dict(mask=32768,objectGuid='1736616'))
        w['playerCorpses'][0]['ownerObservedAliveAfterCreation']=True
        with self.assertRaisesRegex(ValueError,'not observed'): self.r.dead_target('4','Mira',w)
        w=self.corpse_world(); w['playerCorpses'].append(dict(w['playerCorpses'][0],guid='different'))
        with self.assertRaisesRegex(ValueError,'multiple corpse'): self.r.dead_target('4','Mira',w)

    def test_alive_or_existing_offer_is_not_new_res_authority(self):
        w=self.corpse_world(); a,own_w=self.r.frame(); own_w['self']['alive']=True
        with self.assertRaisesRegex(ValueError,'not dead'): self.r.dead_target('4','Mira',w)
        own_w['self']['alive']=False
        a['recovery']['resurrectionOffer']=dict(revision='9',deathEpoch='3',responseWritten=True,outcomeUnknown=True)
        self.assertIsNone(self.r.dead_target('4','Mira',w))

    def test_reviving_owner_keeps_recovery_interaction_custody(self):
        self.r.anchor()
        self.owner.update(alive=False,x=50.)
        self.r.root, self.r.config = self.r.folder, {}
        self.r.groups = Mock(return_value={})
        self.r.rpc, self.r.gm = Mock(), Mock()
        active = {}
        casts = []
        busy_reads = 0

        def frame():
            nonlocal busy_reads
            pending = busy_reads > 0
            if pending:
                busy_reads -= 1
            return dict(self.actions, castPending=pending), self.world
        self.r.frame.side_effect = frame

        def revive(rpc, config, command, **kwargs):
            nonlocal busy_reads
            self.assertEqual(command, '.revive Joel')
            self.owner['alive'] = True
            # The shipped encounter policy releases an interaction to heal.
            self.assertEqual(active.get('interaction'), 'interaction-token')
            busy_reads = 7
            return {'commandTransportWritten': True}

        def call(method, args):
            if method.endswith('spell_toolkit'):
                return {'spells': [{'spellId': 72423, 'known': True}, {'spellId': 21463, 'known': True}]}
            if method.endswith('cast_spell'):
                self.assertEqual(busy_reads, 0, 'earlier healing cast still owns the native writer')
                self.assertEqual(args['targets'], {'mask': 2, 'objectGuid': '3'})
                self.assertEqual(args['spellId'], 21463)
                casts.append(args)
                self.owner.update(self.pos)
                return {'sessionId': self.actions['sessionId']}
            operation, kind = method.split('.')[-1].split('_')
            self.assertIn(kind, ('interaction', 'movement'))
            if kind == 'movement':
                self.assertEqual((args['sessionId'], args['selfGuid'], args['owner']),
                                 ('aw-10', '87', 'wipe-recovery:fixture'))
            if operation == 'acquire':
                if args.get('token') and active.get(kind) != args['token']:
                    raise ValueError('interaction lease expired; acquire a new lease')
                active[kind] = kind + '-token'
                return {'token': active[kind]}
            self.assertEqual(operation, 'release')
            if active.pop(kind, None) != args['token']:
                raise ValueError('interaction lease does not match')
            return {}

        self.r.gm.execute_command.side_effect = revive
        self.r.rpc.call.side_effect = call
        with patch.dict(m.NAMES, {'3':'Joel'}, clear=True):
            self.r.recover('fixture')
        self.assertTrue(self.r.receipt['complete'])
        self.assertEqual((self.r.gm.execute_command.call_count, len(casts), active), (1, 1, {}))
        self.assertTrue(self.r.receipt['revivalObserved']['3']['alive'])
        self.assertTrue(self.r.receipt['returnObserved'])
        self.assertTrue(any(entry.args[0].endswith('acquire_interaction') and entry.args[1].get('owner') == 'recovery' for entry in self.r.rpc.call.call_args_list))

    def test_legacy_uncertain_interaction_cleanup_keeps_original_recovery(self):
        self.r.anchor()
        anchor, _, _ = self.r.validate_anchor()
        steps = {'lease-0': {'phase': 'returned', 'receipt': {'token': 'original'}},
                 'revive-3': {'phase': 'returned', 'receipt': {'commandTransportWritten': True}},
                 'release-lease-0': {'phase': 'unknown_or_rejected'}}
        self.r.receipt = dict(id='old', anchor=anchor, gmSession='aw-10', steps=steps)
        self.r.persist()
        pending = self.r.folder/'pending.json'
        m.save(pending, {'id':'old'})
        self.r.lease = 'original'
        self.r.rpc = Mock()
        with self.assertRaisesRegex(ValueError, 'Original lease acquisition/cleanup is unconfirmed'):
            self.r.recover('later-whisper')
        self.r.rpc.call.assert_not_called()
        self.assertTrue(pending.exists())
        self.assertEqual(self.r.receipt['steps'], steps)

    def test_written_movement_does_not_let_old_world_pose_skip_saved_return(self):
        self.r.anchor()
        self.actions['position'] = dict(self.pos, known=True, mapKnown=True, estimated=True, x=40.)
        self.r.root, self.r.config = self.r.folder, {}
        self.r.groups = Mock(return_value={})
        self.r.rpc, self.r.gm = Mock(), Mock()

        def command(rpc, config, text, **kwargs):
            self.assertEqual(text, '.go xyz 10.0000000 20.0000000 30.0000000 230')
            self.actions['position'].update(self.pos)
            return {'commandTransportWritten': True}

        def call(method, args):
            if method.endswith('spell_toolkit'):
                return {'spells': [{'spellId': 72423, 'known': True}]}
            if method.endswith('acquire_interaction'):
                self.assertEqual(args['owner'], 'recovery')
                return {'token': 'interaction'}
            if method.endswith('release_interaction'):
                return {}
            self.fail('Unexpected operation: ' + method)

        self.r.gm.execute_command.side_effect = command
        self.r.rpc.call.side_effect = call
        with patch.dict(m.NAMES, {'3': 'Joel'}, clear=True):
            self.r.recover('written-pose')
        self.assertTrue(self.r.receipt['complete'])
        self.r.gm.execute_command.assert_called_once()

    def failed_recovery(self, unknown=False, recovery_cast=False):
        self.r.anchor()
        anchor, _, _ = self.r.validate_anchor()
        steps = {'lease-0': {'phase': 'returned', 'receipt': {'token': 'original'}},
                 'return-to-point': {'phase': 'returned', 'receipt': {'commandTransportWritten': True}},
                 'revive-3': {'phase': 'returned', 'receipt': {'commandTransportWritten': True}}}
        if unknown:
            steps['revive-3']['phase'] = 'unknown_or_rejected'
        if recovery_cast:
            steps['recover-3'] = {'phase': 'returned', 'receipt': {'castPending': True}}
        self.r.receipt = dict(id='old', anchor=anchor, gmSession='aw-10', steps=steps,
                              leaseType='movement', phase='running')
        self.r.persist()
        m.save(self.r.folder/'pending.json', {'id':'old'})
        self.r.rpc = Mock()
        self.r.rpc.call.return_value = {}
        self.r.guard = Mock(side_effect=m.RecoveryOriginRefusal('GM written movement left the saved point'))
        with self.assertRaisesRegex(ValueError, 'left the saved point'):
            self.r.recover('fresh-whisper')
        self.assertEqual(self.r.receipt['steps']['revive-3'], steps['revive-3'])
        self.assertEqual(self.r.rpc.call.call_count, 1)  # original exact release only
        self.assertTrue(self.r.rpc.call.call_args.args[0].endswith('release_movement'))
        return self.r.folder/'pending.json'

    def test_local_origin_refusal_closes_only_before_any_recovery_cast(self):
        pending = self.failed_recovery()
        self.assertFalse(pending.exists())
        self.assertEqual(self.r.receipt['phase'], 'failed_before_recovery_cast')
        self.assertIn('Recovery failed old: GM written movement left the saved point', self.r.status_message())
        original = (self.r.folder/'requests'/'old.json').read_bytes()
        self.r.anchor()  # a genuinely new request/anchor is no longer silently blocked
        self.assertEqual(original, (self.r.folder/'requests'/'old.json').read_bytes())

    def test_unknown_revive_keeps_pending_and_exact_error_feedback(self):
        self.assertTrue(self.failed_recovery(unknown=True).exists())
        self.assertEqual(self.r.receipt['phase'], 'held')
        self.assertIn('left the saved point', self.r.status_message())

    def test_returned_recovery_cast_is_not_effect_confirmation(self):
        self.assertTrue(self.failed_recovery(recovery_cast=True).exists())
        self.assertEqual(self.r.receipt['phase'], 'held')

    def test_read_errors_before_and_after_lease_restore_keep_original_pending(self):
        for after_restore in (False, True):
            with self.subTest(after_restore=after_restore), tempfile.TemporaryDirectory() as directory:
                self.r.folder = Path(directory)
                self.r.anchor()
                anchor, _, _ = self.r.validate_anchor()
                self.r.receipt = dict(id='prior', anchor=anchor, gmSession='aw-10',
                    leaseType='interaction', leaseOwner='recovery', steps={
                        'lease-0': dict(phase='returned', receipt={'token':'original'}),
                        'revive-3': dict(phase='returned', receipt={'commandTransportWritten':True})})
                self.r.persist()
                pending = self.r.folder/'pending.json'
                m.save(pending, {'id':'prior'})
                self.r.rpc = Mock()
                if after_restore:
                    def call(method, args):
                        if method.endswith('spell_toolkit'):
                            raise ConnectionError('toolkit unavailable')
                        self.assertEqual(args['token'], 'original')
                        return {'token':'original'}
                    self.r.rpc.call.side_effect = call
                else:
                    self.r.wait = Mock(side_effect=ConnectionError('status unavailable'))
                with self.assertRaises(ConnectionError):
                    self.r.recover('new-whisper')
                self.assertTrue(pending.exists())
                self.assertEqual(self.r.receipt['phase'], 'held')
                if after_restore:
                    self.assertEqual(self.r.receipt['steps']['release-lease-0']['phase'], 'returned')
                else:
                    self.r.rpc.call.assert_not_called()
                    del self.r.wait

    def unobserved_command(self, kind):
        self.r.anchor()
        self.r.groups = Mock(return_value={})
        self.r.root, self.r.config = self.r.folder, {}
        self.r.rpc, self.r.gm = Mock(), Mock()
        issued, lease = [], [None]
        def displace():
            self.actions['position'] = dict(self.pos, known=True, mapKnown=True, estimated=True, x=46.)
        if kind == 'revive':
            self.owner.update(alive=False, x=50.)
        else:
            displace()
        def command(rpc, config, text, **kwargs):
            issued.append(text)
            if kind == 'revive':
                displace()
            return dict(commandTransportWritten=True, completion='effect_not_yet_verified')
        def call(method, args):
            if method.endswith('acquire_interaction'):
                lease[0] = lease[0] or 'original'
                return dict(token=lease[0])
            if method.endswith('release_interaction'):
                self.assertEqual(args['token'], lease[0])
                lease[0] = None
                return {}
            if method.endswith('spell_toolkit'):
                return {'spells':[{'spellId':72423,'known':True},{'spellId':21463,'known':True}]}
            self.fail('Unexpected operation ' + method)
        self.r.rpc.call.side_effect = call
        self.r.gm.execute_command.side_effect = command
        with patch.dict(m.NAMES, {'3':'Joel'}, clear=True), patch.object(m.time, 'monotonic', side_effect=itertools.count()), patch.object(m.time, 'sleep'):
            for request in ('original-whisper', 'next-whisper'):
                if kind == 'revive':
                    self.actions.pop('position', None)
                with self.assertRaises(ValueError):
                    self.r.recover(request)
        self.assertEqual(len(issued), 1, issued)
        self.assertEqual(self.r.receipt['id'], 'original-whisper')
        self.assertTrue((self.r.folder/'pending.json').exists())
        self.assertEqual(self.r.receipt['phase'], 'held')

    def test_unobserved_return_never_repeats_on_new_whisper(self):
        self.unobserved_command('return')

    def test_unobserved_named_revive_never_repeats_on_new_whisper(self):
        self.unobserved_command('revive')

if __name__=='__main__': unittest.main()
