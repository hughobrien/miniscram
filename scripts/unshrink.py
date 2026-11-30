"""Restore a redumper dump from the files `shrink` leaves behind.

Usage: nix run .#unshrink -- <path to any file with the dump's base name>
"""

import glob
import shlex
import shutil
import subprocess
import sys
from pathlib import Path


def run(*args: str) -> None:
    """Echo the command to stderr (like `set -x`), then run it; stop on failure."""
    print("+ " + shlex.join(args), file=sys.stderr)
    subprocess.run(list(args), check=True)


def matches(pattern: str) -> list[str]:
    """Expand a glob like zsh does: sorted, and an unmatched pattern is an error."""
    found = sorted(glob.glob(pattern))
    if not found:
        print(f"zsh: no matches found: {pattern}", file=sys.stderr)
        sys.exit(1)
    return found


def main(argv: list[str]) -> int:
    if len(argv) < 2:
        print("unshrink: parameter not set: $1", file=sys.stderr)
        return 1
    # zsh `${1:r}`: drop the last extension of the final path component.
    base = str(Path(argv[1]).with_suffix("")) if Path(argv[1]).suffix else argv[1]

    # chd gets you the bin & cue
    run("chdman", "extractcd", "-i", f"{base}.chd", "-o", f"{base}.cue")
    run("rm", "-fv", f"{base}.chd")

    # bin & cue & miniscram get you the scram
    run("nix", "run", "github:hughobrien/miniscram", "--", "unpack", f"{base}.miniscram")
    run("rm", "-fv", f"{base}.miniscram")
    run("rm", "-fv", f"{base}.cue", *matches(glob.escape(base) + "*.bin"))

    # uncomp the state and subcode
    run("zstd", "-dv", "--rm", f"{base}.state.zst")
    run("zstd", "-dv", "--rm", f"{base}.subcode.zst")

    # toc should be already present

    # split uses scram, state, subcode, toc to generate original cue and bins
    print(f"+ cp {shlex.quote(base)}.log {shlex.quote(base)}.log.orig", file=sys.stderr)
    shutil.copyfile(f"{base}.log", f"{base}.log.orig")
    run("redumper", "disc", "--continue", "split", f"--image-name={base}")
    print(f"+ mv {shlex.quote(base)}.log.orig {shlex.quote(base)}.log", file=sys.stderr)
    Path(f"{base}.log.orig").replace(f"{base}.log")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
