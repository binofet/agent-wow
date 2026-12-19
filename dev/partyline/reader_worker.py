"""Isolate the site-specific release verifier from the output and credential."""
import hashlib
import sys
from pathlib import Path


def run(adapter, digest):
    path = Path(adapter)
    source = path.read_bytes()
    if hashlib.sha256(source).hexdigest() != digest:
        raise ValueError("release verifier changed")
    sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
    namespace = {"__name__": "verified_source", "__file__": str(path)}
    exec(compile(source, str(path), "exec"), namespace)
    namespace["stream"]()


if __name__ == "__main__":
    run(*sys.argv[1:])
