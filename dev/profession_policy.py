"""Compose the maintained Wrath profession Lua sources."""

SUPPORT = ("registry", "training", "lockpicking")


def bundle_source(behaviors):
    directory = behaviors / "professions"

    def read(name):
        return f"(function()\n{(directory / (name + '.lua')).read_text(encoding='utf-8')}\nend)()"

    definitions = ",\n".join(read(path.stem) for path in sorted(directory.glob("*.lua")) if path.stem not in SUPPORT)
    return (f"local encounter_professions=(function()\nlocal definitions={{\n{definitions}\n}}\n"
            f"local new_registry={read('registry')}\nreturn new_registry(definitions)\nend)()\n"
            f"encounter_professions.training={read('training')}(encounter_professions)\n"
            f"encounter_professions.lockpicking={read('lockpicking')}\n")
