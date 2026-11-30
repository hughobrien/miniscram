"""Pack a redumper dump into a CHD plus zstd-compressed state and subcode.

Usage: nix run .#shrink -- <path to the .cue, or any file with the dump's base name>
"""

import glob
import shlex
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
        print("shrink: parameter not set: $1", file=sys.stderr)
        return 1
    # zsh `${1:r}`: drop the last extension of the final path component.
    base = str(Path(argv[1]).with_suffix("")) if Path(argv[1]).suffix else argv[1]

    run("nix", "run", "github:hughobrien/miniscram", "--", "pack", f"{base}.cue")

    run("chdman", "createcd", "-i", f"{base}.cue", "-o", f"{base}.chd")
    run("rm", "-fv", f"{base}.cue", *matches(glob.escape(base) + "*.bin"))

    run("zstd", "-T0v19e", "--rm", f"{base}.state")
    run("zstd", "-T0v19e", "--rm", f"{base}.subcode")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
