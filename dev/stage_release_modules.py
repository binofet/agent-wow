#!/usr/bin/env python3
"""Write a release's module folders so a client can load them without the source tree.

usage: stage_release_modules.py --source <repo> --out <dir> --image <module>=<image> ... [--agent-wow <binary>]

Each module of <repo>/modules gets <dir>/<module>/ with its module.yaml, its module.pb and a compose.yaml. The
compose file is the module's own, with its build section replaced by the given image, so its ${...} defaults still
come from the operator's environment when it starts. Every module needs an image; an image for a module the
source does not have is refused.

With --agent-wow, the staged folder is then loaded by that client's own `module describe`, which reads every
manifest, descriptor and compose file, so a folder the client cannot load fails the release here and not in a
running match.
"""

import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

import yaml


class StageError(Exception):
    pass


def pinned_compose(path, image):
    compose = yaml.safe_load(path.read_text())
    services = compose.get("services") if isinstance(compose, dict) else None
    if not isinstance(services, dict) or not services:
        raise StageError(f"{path}: no services")
    for name, service in services.items():
        if not isinstance(service, dict):
            raise StageError(f"{path}: service {name} is not a mapping")
        service.pop("build", None)
        service["image"] = image
    return yaml.safe_dump(compose, sort_keys=False, default_flow_style=False)


def stage(source, out, images):
    modules = sorted(path.parent for path in (source / "modules").glob("*/module.yaml"))
    names = {module.name for module in modules}
    unknown = sorted(set(images) - names)
    if unknown:
        raise StageError("images for modules the source does not have: " + ", ".join(unknown))
    missing = sorted(names - set(images))
    if missing:
        raise StageError("no image for: " + ", ".join(missing))
    for module in modules:
        target = out / module.name
        target.mkdir(parents=True, exist_ok=True)
        for name in ("module.yaml", "module.pb"):
            if not (module / name).is_file():
                raise StageError(f"{module.name}: {name} is missing")
            shutil.copyfile(module / name, target / name)
        (target / "compose.yaml").write_text(pinned_compose(module / "compose.yaml", images[module.name]))
    return [module.name for module in modules]


def validate(binary, out):
    """Load the staged folder with the client's own module loader."""
    with tempfile.TemporaryDirectory() as work:
        config = Path(work) / "config.yaml"
        config.write_text(yaml.safe_dump({"module_dir": str(out.resolve())}))
        result = subprocess.run([str(binary), "--config", str(config), "module", "describe"], cwd=work,
                                capture_output=True, text=True, timeout=120)
    if result.returncode != 0:
        raise StageError("the client cannot load the staged modules: " + (result.stderr or result.stdout).strip()[-600:])


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--source", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    parser.add_argument("--image", action="append", default=[], metavar="MODULE=IMAGE")
    parser.add_argument("--agent-wow", type=Path)
    args = parser.parse_args(argv)
    images = {}
    for item in args.image:
        name, separator, image = item.partition("=")
        if not separator or not name or not image or name in images:
            parser.error(f"--image must be MODULE=IMAGE, once per module: {item}")
        images[name] = image
    try:
        staged = stage(args.source, args.out, images)
        if args.agent_wow:
            validate(args.agent_wow, args.out)
    except (StageError, OSError, yaml.YAMLError) as error:
        print(f"stage_release_modules: {error}", file=sys.stderr)
        return 1
    print(f"staged {len(staged)} modules in {args.out}" + (" and the client loads them" if args.agent_wow else ""))
    return 0


if __name__ == "__main__":
    sys.exit(main())
