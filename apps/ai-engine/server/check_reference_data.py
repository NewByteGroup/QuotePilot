"""Offline preflight for trusted RFQ reference snapshots."""

import argparse
from pathlib import Path

from pydantic import ValidationError

from server.extraction import ReferenceData


def _main() -> None:
    parser = argparse.ArgumentParser(
        description=(
            "Validate a trusted RFQ reference snapshot without starting the server."
        )
    )
    parser.add_argument("path", type=Path)
    args = parser.parse_args()
    try:
        snapshot = ReferenceData.model_validate_json(args.path.read_bytes())
    except (OSError, ValidationError):
        parser.exit(1, "Invalid or unreadable RFQ reference snapshot.\n")
    print(
        f"Reference snapshot {snapshot.version}: "
        f"{len(snapshot.locodes)} LOCODEs, {len(snapshot.ncm)} NCM codes"
    )


if __name__ == "__main__":
    _main()
