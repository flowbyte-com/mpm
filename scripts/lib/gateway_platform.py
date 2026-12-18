#!/usr/bin/env python3
"""Single Linux x86_64 platform policy for gateway trusted assets.

The official OpenAI tunnel-client artifact is published for Linux x86_64
and its archive/executable digests are compiled into the gateway. Every
acquisition, staging and source-install path consults this module before
downloading or modifying an installation, so unsupported hosts fail
explicitly instead of staging an x86_64 executable that cannot run.

Adding another architecture is deliberately out of scope for this slice.
"""

from __future__ import annotations

import platform
import sys

SUPPORTED_SYSTEM = "Linux"
SUPPORTED_MACHINE = "x86_64"
SUPPORTED_LABEL = "Linux x86_64"


def platform_refusal(system: str | None = None, machine: str | None = None) -> str | None:
    """Return a clear refusal message outside Linux x86_64, else None."""
    if system is None:
        system = platform.system()
    if machine is None:
        machine = platform.machine()
    normalized_system = (system or "").strip()
    normalized_machine = (machine or "").strip().lower()
    if normalized_system == SUPPORTED_SYSTEM and normalized_machine in (SUPPORTED_MACHINE, "amd64"):
        return None
    return (
        f"unsupported platform {normalized_system or 'unknown'} {normalized_machine or 'unknown'}; "
        f"the official gateway tunnel client and trusted assets are supported only on "
        f"{SUPPORTED_LABEL}; refusing before any download or installation change"
    )


def require_supported_platform() -> None:
    """Exit with a clear diagnostic when the host is not Linux x86_64."""
    refusal = platform_refusal()
    if refusal:
        print(f"gateway platform: {refusal}", file=sys.stderr)
        raise SystemExit(1)


def main() -> int:
    refusal = platform_refusal()
    if refusal:
        print(f"gateway_platform: {refusal}", file=sys.stderr)
        return 1
    print(f"gateway_platform: supported platform {SUPPORTED_LABEL}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
