import importlib.machinery,importlib.util,unittest
from pathlib import Path

ROOT=Path(__file__).resolve().parent.parent
_loader=importlib.machinery.SourceFileLoader('build_creature_control',str(ROOT/'dev/build-creature-control'))
_spec=importlib.util.spec_from_loader(_loader.name,_loader)
build_cc=importlib.util.module_from_spec(_spec);_loader.exec_module(build_cc)

TEMPLATES="""CREATE TABLE `creature_template` (
  `entry` int unsigned NOT NULL DEFAULT '0',
  `name` char(100) NOT NULL DEFAULT '0',
  `rank` tinyint unsigned NOT NULL DEFAULT '0',
  `type` tinyint unsigned NOT NULL DEFAULT '0',
  `type_flags` int unsigned NOT NULL DEFAULT '0',
  `CreatureImmunitiesId` int NOT NULL DEFAULT '0',
  PRIMARY KEY (`entry`)
);
INSERT INTO `creature_template` VALUES
(6,'Kobold, the \\'Vermin\\'',0,7,0,0),
(11496,'Immol\\'thar',1,3,4,-251),
(3460603,'Late entry',3,7,0,0);
"""
IMMUNITIES="""CREATE TABLE `creature_immunities` (
  `ID` int NOT NULL,
);
INSERT INTO `creature_immunities` VALUES
(-251,0,0,1226210998,'','',0,0,'mech=0x248B3F5B(CHARM|POLYMORPH)');
"""

class BuildTests(unittest.TestCase):
    def test_packs_type_rank_boss_flag_and_mask_index(self):
        creatures,masks=build_cc.build(TEMPLATES,IMMUNITIES)
        self.assertEqual(masks,[1226210998])
        self.assertEqual(creatures,{6:7,11496:3+16*1+128+256*1,3460603:7+16*3})
    def test_quoted_commas_and_escapes_do_not_shift_columns(self):
        self.assertEqual(build_cc.build(TEMPLATES,IMMUNITIES)[0][6],7)
    def test_missing_immunity_row_is_an_error(self):
        with self.assertRaises(SystemExit):build_cc.build(TEMPLATES.replace('-251);','-999);').replace("-251),","-999),"),IMMUNITIES)
    def test_render_is_fixed_width_and_sorted(self):
        creatures,masks=build_cc.build(TEMPLATES,IMMUNITIES)
        text=build_cc.render(creatures,masks,'c'*40,['t'*64,'i'*64])
        self.assertIn('M.records="000000600007001149600403346060300055"',text)
        self.assertIn('M.record_width=12',text)
    def test_checked_in_module_was_generated_from_the_pinned_commit(self):
        import json
        commit=json.loads((ROOT/'pkg/gamecatalog/catalog.json').read_text())['sourceCommit']
        text=(ROOT/'behaviors/creature-control.lua').read_text()
        self.assertIn('(commit %s;'%commit,text)
        self.assertEqual(text[text.index('local function bit'):],build_cc.FOOTER[build_cc.FOOTER.index('local function bit'):])

if __name__=='__main__':unittest.main()
