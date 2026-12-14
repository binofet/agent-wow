"""Check the actual standalone disposal adapter and its CLI execution profile."""
import os
from pathlib import Path
import unittest
from unittest.mock import patch

import item_disposal as disposal


def armor_context(entry):
    source_guid = '4611686018427387905'
    worn_guid = '4611686018427387906'
    source = dict(bag=0, slot=3, itemGuid=source_guid, entry=entry, stackCount=1)
    instance = dict(enhancementsKnown=True, durabilityKnown=True, durability=20, maxDurability=22)
    slots = [dict(bag=0, slot=slot) for slot in range(16)]
    slots[3] = dict(source, metadataKnown=True, **instance)
    bags = [dict(bag=0, slotKnown=True, contentsKnown=True, slotCount=16, slots=slots)]
    bags.extend(dict(bag=bag, slotKnown=True, contentsKnown=True) for bag in range(1, 5))
    equipment = [dict(slot=slot, slotKnown=True) for slot in range(19)]
    equipment[4].update(itemGuid=worn_guid, entry=entry+1, stackCount=1, metadataKnown=True,
        enhancementsKnown=True, durabilityKnown=True, durability=30, maxDurability=40)
    worn = dict(itemId=entry+1, available=True, itemClass=4, subclass=1, inventoryType=5,
        quality=1, armor=25, armorComparisonKnown=True, stats=[])
    destination = dict(equipmentSlot=4, expectedEquippedItemGuid=worn_guid, eligible=False,
        blockedReason='actual_class_race_level_required')
    inventory = dict(sessionId='disposal-test', selfGuid='4', inventoryKnown=True,
        inventoryRevision='11', inventoryBags=bags, equipmentKnown=True, equipmentRevision='12',
        equipment=equipment, items=[dict(item=source, metadataKnown=True,
            gearFacts=dict(instance, destinations=[destination]))], gearContext=dict(templates={str(entry+1): worn}))
    world = dict(self=dict(guid='4', present=True), inventoryKnown=True, inventoryRevision='11',
        selfEquipmentKnown=True, selfEquipmentRevision='12', selfEquipment=equipment,
        selfQuestLogKnown=True, selfQuestLogRevision='13', selfQuestLog=[dict(slot=slot) for slot in range(25)])
    journal = dict(sessionId='disposal-test', questLogRevision='13', entries=[])
    return dict(inventory=inventory, world=world, journal=journal, source=source)


class ItemDisposalProfileTests(unittest.TestCase):
    def test_only_default_gray_armor_uses_session_profile(self):
        binary = os.environ.get('BUDDY_LUAPOLICY_TEST_BINARY')
        if not binary or not Path(binary).is_file() or not os.access(binary, os.X_OK):
            raise RuntimeError('build cmd/luapolicy and set BUDDY_LUAPOLICY_TEST_BINARY to its executable')
        entry = 907000
        item = dict(itemId=entry, available=True, itemClass=4, subclass=1, inventoryType=5,
            sellPrice=5, armor=20, armorComparisonKnown=True, rawTemplateFacts={'maxDurability': 22})
        context = armor_context(entry)
        misc = dict(itemId=entry, available=True, itemClass=15, sellPrice=5, rawTemplateFacts={})
        explicit = disposal.runtime.Bridge(binary, disposal.ROOT/'modules', execution_ms=100)
        # These assertions pin the per-call execution profile the host selects. The
        # persistent server carries that profile too (covered in test_task_runtime.py);
        # here we force the one-shot fallback so the profile carriage is observed on a
        # real luapolicy argv, exactly as the fallback path must carry it.
        with patch.dict(os.environ, {'BUDDY_LUAPOLICY_BINARY': binary}), \
                patch.object(disposal.runtime, '_server_for',
                    side_effect=disposal.runtime._PolicyServerDead('fork-profile coverage')), \
                patch.object(disposal.runtime.subprocess, 'run', wraps=disposal.runtime.subprocess.run) as invokes:
            gray = disposal.classify(item, 'gray_armor_destroy', context=context)
            self.assertEqual(gray, {'status': 'eligible', 'reason': 'known_worn_armor_dominates'})
            self.assertEqual(disposal.classify(misc), {'status': 'eligible', 'reason': 'ordinary_gray_miscellaneous'})
            self.assertEqual(disposal.classify(misc, 'misc_destroy'),
                {'status': 'eligible', 'reason': 'ordinary_gray_miscellaneous'})
            self.assertEqual(disposal.classify(item, 'gray_armor_destroy', context=context, bridge=explicit), gray)
        flags = [argv[5:argv.index('--source')] for (argv,) in (call.args for call in invokes.call_args_list)]
        self.assertEqual(flags, [['--execution-profile', 'session'], [], [], ['--execution-ms', '100']])
