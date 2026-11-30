"""Module runner for the private ai-engine HTTP host.

Example:
    ``python -m server`` starts the factory app on optional ``HOST`` or loopback
    127.0.0.1 using ``PORT`` or 8000, with request logs emitted as bare JSON.
"""

from __future__ import annotations

import os
from copy import deepcopy
from typing import Any

import uvicorn
from uvicorn.config import LOGGING_CONFIG


def request_log_config() -> dict[str, Any]:
    """Return uvicorn logging config with bare-JSON request logs.

    Example:
        >>> uvicorn.run(
        ...     "server.app:build_app",
        ...     factory=True,
        ...     access_log=False,
        ...     log_config=request_log_config(),
        ... )
    """
    config = deepcopy(LOGGING_CONFIG)
    config["formatters"]["quotepilot_json"] = {"format": "%(message)s"}
    config["handlers"]["quotepilot_json"] = {
        "class": "logging.StreamHandler",
        "formatter": "quotepilot_json",
        "stream": "ext://sys.stdout",
    }
    config["loggers"]["quotepilot.ai_engine.requests"] = {
        "handlers": ["quotepilot_json"],
        "level": "INFO",
        "propagate": False,
    }
    return config


def _local_port() -> int:
    return int(os.getenv("PORT", "").strip() or "8000")


def _listen_host() -> str:
    return os.getenv("HOST", "").strip() or "127.0.0.1"


if __name__ == "__main__":
    uvicorn.run(
        "server.app:build_app",
        factory=True,
        host=_listen_host(),
        port=_local_port(),
        access_log=False,
        log_config=request_log_config(),
    )
