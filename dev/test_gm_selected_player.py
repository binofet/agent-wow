import struct,tempfile,types,unittest
from pathlib import Path
from unittest.mock import patch
import gm_tasks as gm

class SelectedPlayerTests(unittest.TestCase):
 def rpc(self):
  state=types.SimpleNamespace(cap=True,target='3',worldTarget='0',sid='aw-123',connection='own-connection',visit='9',hidden=False)
  def call(method,params):
   if method=='session.describe':return dict(sessionId=state.sid,characterGuid='87',selectedCommandScopeSupported=state.cap)
   if method=='buddy-world.snapshot':return dict(visitRevision='2',self=dict(guid='87',present=True,mapKnown=True,mapId=209,targetKnown=True,targetGuid=state.worldTarget),nearbyPlayers=[] if state.hidden else [dict(guid=state.target,present=True,mapKnown=True,mapId=209)],selfMotionAuthority=dict(selfGuid='87',visitRevision='2',transportScope=dict(connectionId=state.connection,selfGuid='87',visitBound=True,visitRevision=state.visit,mapId=209)))
   return dict(sessionId=state.sid,selfGuid='87')
  state.call=call;return state
 def test_skill_uses_ordered_selection_without_inventing_echo(self):
  rpc=self.rpc();wires=[]
  def run(*args,**kwargs):wires.append(kwargs['input']);return types.SimpleNamespace(returncode=0,stdout=b'grpc-status: 0\r\n')
  with tempfile.TemporaryDirectory() as folder,patch.object(gm.subprocess,'run',side_effect=run):
   out=gm.execute_command(rpc,dict(writerRoot=str(Path(folder).resolve())),'.setskill 186 230 300',select_guid='3',expected_session='aw-123')
  self.assertTrue(out['selectionTransportWritten']);self.assertTrue(out['commandTransportWritten']);self.assertFalse(out['selection']['selectionMatches']);self.assertEqual(out['selection']['observedTargetGuid'],'0')
  self.assertFalse(out['gameEffectClaimed']);self.assertEqual(len(wires),2)
  self.assertIn(b'\x88\x01\x03',wires[1]);self.assertNotIn(b'\x88\x01\x03',wires[0])
  self.assertIn(b'.setskill 186 230 300\0',wires[1])
 def test_old_host_refuses_before_even_selection(self):
  rpc=self.rpc();rpc.cap=False
  with tempfile.TemporaryDirectory() as folder,patch.object(gm.subprocess,'run') as run:
   out=gm.execute_command(rpc,dict(writerRoot=str(Path(folder).resolve())),'.setskill 186 230 300',select_guid='3')
  self.assertIn('unsupported',out['completion']);run.assert_not_called()
 def test_hidden_player_or_changed_visit_never_gets_command(self):
  for mode in ('hidden','disappears','missing_scope','visit','body','unknown_selection'):
   with self.subTest(mode=mode),tempfile.TemporaryDirectory() as folder:
    rpc=self.rpc();rpc.hidden=mode=='hidden';writes=[]
    def run(*args,**kw):
     writes.append(kw['input'])
     if mode=='disappears':rpc.hidden=True
     if mode=='missing_scope':rpc.connection=''
     if mode=='visit':rpc.visit='10'
     if mode=='body':rpc.sid='aw-456'
     return types.SimpleNamespace(returncode=1 if mode=='unknown_selection' else 0,stdout=b'grpc-status: 0\r\n')
    with patch.object(gm.subprocess,'run',side_effect=run):
     if mode in ('hidden','unknown_selection'):
      with self.assertRaises((ValueError,RuntimeError)):gm.execute_command(rpc,dict(writerRoot=str(Path(folder).resolve())),'.setskill 186 230 300',select_guid='3')
     else:
      out=gm.execute_command(rpc,dict(writerRoot=str(Path(folder).resolve())),'.setskill 186 230 300',select_guid='3');self.assertFalse(out['commandTransportWritten']);self.assertTrue(out['selectionTransportWritten']);self.assertFalse(out['gameEffectClaimed'])
    self.assertEqual(len(writes),0 if mode=='hidden' else 1)
 def test_command_uncertainty_retains_selection_without_effect_claim(self):
  rpc=self.rpc();writes=[]
  def run(*args,**kw):
   writes.append(kw['input']);return types.SimpleNamespace(returncode=0 if len(writes)==1 else 1,stdout=b'grpc-status: 0\r\n')
  with tempfile.TemporaryDirectory() as folder,patch.object(gm.subprocess,'run',side_effect=run):
   with self.assertRaises(RuntimeError) as error:gm.execute_command(rpc,dict(writerRoot=str(Path(folder).resolve())),'.setskill 186 230 300',select_guid='3')
  receipt=error.exception.gm_receipt
  self.assertTrue(receipt['selectionTransportWritten']);self.assertTrue(receipt['commandOutcomeUnknown']);self.assertIsNone(receipt['commandTransportWritten'])
  self.assertFalse(receipt['gameEffectClaimed']);self.assertEqual(len(writes),2)
 def test_generic_receipts_do_not_acquire_physical_history(self):
  rpc=self.rpc()
  generic=gm.selection_evidence(rpc,'aw-123','3')
  self.assertNotIn('physicalVisit',generic);self.assertNotIn('requestedPlayerPresent',generic)
  scoped=gm.selection_evidence(rpc,'aw-123','3',player_input=True)
  self.assertEqual(set(scoped['physicalVisit']),{'selfGuid','visitRevision','transportScope'})
  self.assertEqual(set(scoped['physicalVisit']['transportScope']),{'connectionId','selfGuid','visitBound','visitRevision','mapId'})
 def test_only_exact_skill_grammar_uses_new_binding(self):
  for command in ('.die','.damage 200','.modify hp 200','.setskill 186 301 300','.setskill 0 230 300','.setskill 186 0 300','.setskill 186 230 300 extra'):
   self.assertFalse(gm._selected_player_skill_command(command))
  self.assertTrue(gm._selected_player_skill_command('.setskill 186 230 300'))
