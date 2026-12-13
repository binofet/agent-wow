"""`gm-task add_consumables`: hand a player the consumable kit an editable Lua policy picks.

The host reads the selected player's public class and level, asks
behaviors/gm-consumables.lua which items fit, and sends one `.additem` per row
through the ordinary selected-target GM command path. It never claims the items
arrived: inspect the player's own inventory afterwards.
"""
import re

MAX_ITEMS=32
MAX_COUNT=200


def target_facts(world,guid,class_id=None,level=None):
    """Class and level of the target: explicit values, else the GM's own public observation."""
    row={}
    for player in [world.get('self',{}),world.get('owner',{}),*world.get('nearbyPlayers',[])]:
        if isinstance(player,dict) and str(player.get('guid'))==str(guid) and player.get('present') is True:
            row=player;break
    if class_id is None and row.get('classKnown') is True:class_id=row.get('classId')
    if level is None and row.get('levelKnown') is True:level=row.get('level')
    for name,value,top in (('class',class_id,11),('level',level,80)):
        if type(value) is not int or not 1<=value<=top:
            raise ValueError('consumables_target_%s_unobserved: stand the GM near the player or pass it explicitly'%name)
    return dict(classId=class_id,level=level,observed=bool(row))


def select(bridge,policy_source,class_id,level):
    """Evaluate the Lua kit policy. Returns its validated item rows."""
    wrapped=('local policy=(function()\n'+policy_source+'\nend)()\n'
        'return {decide=function(input) return policy.select(input) end}\n')
    result=bridge.evaluate(wrapped,dict(classId=class_id,level=level))
    if not isinstance(result,dict) or result.get('available') is not True:
        raise ValueError('consumables_policy_refused: '+str((result or {}).get('reason') if isinstance(result,dict) else 'invalid_result'))
    items=result.get('items')
    if not isinstance(items,list) or not 1<=len(items)<=MAX_ITEMS:raise ValueError('consumables_policy_item_bound')
    out,seen=[],set()
    for row in items:
        item,count=(row or {}).get('itemId'),(row or {}).get('count')
        # Lua numbers arrive as floats; an item id or count must still be a whole number.
        if isinstance(item,float) and item.is_integer():item=int(item)
        if isinstance(count,float) and count.is_integer():count=int(count)
        if type(item) is not int or not 1<=item<2**31 or type(count) is not int or not 1<=count<=MAX_COUNT or item in seen:
            raise ValueError('consumables_policy_invalid_row')
        name=row.get('name') if isinstance(row.get('name'),str) and re.fullmatch(r"[ -~]{1,64}",row.get('name')) else ''
        seen.add(item);out.append(dict(itemId=item,count=count,kind=str(row.get('kind') or ''),name=name))
    return out


def give(execute,items,guid):
    """Send one .additem per row to the selected player. Stops at the first unwritten command."""
    sent=[]
    for row in items:
        command='.additem %d %d'%(row['itemId'],row['count'])
        result=execute(command,guid)
        written=result.get('commandTransportWritten') is True
        sent.append(dict(row,command=command,commandTransportWritten=written,
            completion=result.get('completion'),commandError=result.get('commandError')))
        if not written:break
    return sent
