"""Deterministic source composition; all class decisions remain in Lua."""
from pathlib import Path
import json

def bundle_source(behaviors=None):
    behaviors=Path(behaviors) if behaviors is not None else Path(__file__).resolve().parents[1]/"behaviors"
    parts=["local class_modules={}\n"]
    for path in sorted((behaviors/"classes").glob("*.lua")):
        if not path.stem.isascii() or not path.stem.isalpha() or not path.stem.islower():
            continue
        parts.append("class_modules["+json.dumps(path.stem)+"]=(function()\n"+path.read_bytes().decode("utf-8")+"\nend)()\n")
    parts.append("local encounter_classes=(function()\n"+(behaviors/"class-registry.lua").read_bytes().decode("utf-8")+"\nend)()\n")
    return "".join(parts)
