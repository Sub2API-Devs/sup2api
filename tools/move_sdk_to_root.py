#!/usr/bin/env python3
"""Rewrites a checkout for the Go SDK at the repository root.

next/sdk and next/runtime-contract became sdk and runtime-contract, and their
module paths lost the "next/" element. Run this from anywhere in a checkout:

    python3 tools/move_sdk_to_root.py

It moves the two directories if they are still under next/, rewrites every
reference to them (imports, go.mod, go.work, proto go_package, scripts, docs),
reformats the Go files it touched and tidies the go.mod files (the order of
imports and requirements changes) and regenerates sdk/gen when the protos
changed. Running it again changes nothing.

On a branch made before the move: run it, commit, then merge develop. In
another repository that requires the SDK: run a copy of it there. Needs go and
gofmt on PATH, and buf with its two plugins (CONTRACTS §2) when protos
changed. Paths that reach the modules through a relative directory
(../sdk/...) in code other than go.mod and go.work, and Docker build contexts,
are not rewritten.
"""
import os
import re
import subprocess
import sys

MODULES = ("sdk", "runtime-contract")
REFERENCE = re.compile(rb"(?<![\w.-])next/(sdk|runtime-contract)(?![\w-])")
REPLACE = re.compile(r"(=> )(\.\.?/[^\s]*?)(sdk|runtime-contract)(?=\s|$)")
USE = re.compile(r"^(\s*(?:use )?)\./(sdk|runtime-contract)$", re.M)
# History: release notes and deployment records name the paths of their time.
HISTORY = re.compile(r"^(CHANGELOG\.md|next/deploy/gateway/(ovh|ec2pool|clicodeplus)/README\.md)$")


def git(*args):
    return subprocess.run(["git", *args], check=True, capture_output=True, text=True).stdout


def replace_dirs(path, text):
    """Points the local replaces of a go.mod at the moved modules."""
    here = os.path.dirname(path)

    def fix(m):
        old = os.path.normpath(os.path.join(here, m[2] + m[3]))
        if os.path.exists(os.path.join(old, "go.mod")) or old != os.path.join("next", m[3]):
            return m[0]
        return m[1] + os.path.relpath(m[3], here).replace(os.sep, "/")

    return REPLACE.sub(fix, text)


def main():
    os.chdir(git("rev-parse", "--show-toplevel").strip())
    for name in MODULES:
        if os.path.exists(f"next/{name}/go.mod"):
            git("mv", f"next/{name}", name)

    changed = []
    for path in git("ls-files", "-z").split("\0"):
        if not os.path.isfile(path) or os.path.islink(path) or HISTORY.match(path):
            continue
        # Generated descriptors hold the length of go_package: buf writes them.
        if path.endswith(".pb.go") or path == "tools/move_sdk_to_root.py":
            continue
        with open(path, "rb") as f:
            old = f.read()
        if b"\0" in old:
            continue
        new = REFERENCE.sub(rb"\1", old)
        name = os.path.basename(path)
        if name == "go.mod":
            new = replace_dirs(path, new.decode()).encode()
        elif name == "go.work" and os.path.exists("sdk/go.mod"):
            new = USE.sub(r"\1../\2", new.decode()).encode()
        if new != old:
            with open(path, "wb") as f:
                f.write(new)
            changed.append(path)

    go_files = [p for p in changed if p.endswith(".go")]
    for i in range(0, len(go_files), 500):
        subprocess.run(["gofmt", "-w", *go_files[i : i + 500]], check=True)
    if any(p.startswith("sdk/proto/") for p in changed):
        subprocess.run(["buf", "generate"], cwd="sdk", check=True)
    # The new module paths sort differently.
    env = {**os.environ, "GOWORK": "off"}
    for path in changed:
        if os.path.basename(path) == "go.mod":
            subprocess.run(["go", "mod", "tidy"], cwd=os.path.dirname(path), env=env, check=True)
    if "next/go.work" in changed:
        subprocess.run(["go", "work", "sync"], cwd="next", check=True)
    print(f"rewrote {len(changed)} files")


if __name__ == "__main__":
    sys.exit(main())
