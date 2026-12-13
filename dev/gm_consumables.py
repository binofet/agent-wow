"""`gm-task add_consumables`: hand a player the consumable kit an editable Lua policy picks.

The host reads the player's class and level (from the player's own public RPC,
or given explicitly), asks behaviors/gm-consumables.lua which items fit, and
sends one name-addressed `.additem <Name> <item> <count>` per row through the
ordinary GM command path. The GM does not need to be near the player. It never claims the items
arrived: inspect the player's own inventory afterwards.
"""
import re

MAX_ITEMS=32
MAX_COUNT=200


def target_facts(own,class_id=None,level=None):
    """Class and level of the player: explicit values, else the player's own public self observation."""
    own=own if isinstance(own,dict) else {}
    observed=own.get('present',True) is not False and bool(own)
    if class_id is None and observed and own.get('classKnown') is True:class_id=own.get('classId')
    if level is None and observed and own.get('levelKnown') is True:level=own.get('level')
    for name,value,top in (('class',class_id,11),('level',level,80)):
        if type(value) is not int or not 1<=value<=top:
            raise ValueError('consumables_target_%s_unobserved: pass --player-rpc for a companion or --class-id and --level'%name)
    return dict(classId=class_id,level=level,observed=observed)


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


def give(execute,items,name):
    """Send one name-addressed .additem per row. Stops at the first unwritten command.

    The realm's .additem gives to the named player; without a name it fell back
    to the GM's own bags even with the player selected, so a name is required.
    """
    if not isinstance(name,str) or not re.fullmatch(r'[A-Za-z]{2,12}',name):raise ValueError('confirmed player character name required')
    sent=[]
    for row in items:
        command='.additem %s %d %d'%(name,row['itemId'],row['count'])
        try:result=execute(command)
        except Exception as error:
            # Keep the record of rows already sent; this row's outcome is unknown, not retried.
            sent.append(dict(row,command=command,commandTransportWritten=False,completion='unknown',commandError='%s: %s'%(type(error).__name__,error)))
            break
        written=result.get('commandTransportWritten') is True
        sent.append(dict(row,command=command,commandTransportWritten=written,
            completion=result.get('completion'),commandError=result.get('commandError')))
        if not written:break
    return sent
