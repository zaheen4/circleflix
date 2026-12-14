"""aria2c JSON-RPC client.

Spawns aria2c with RPC bound to an ephemeral localhost port and drives it
over ``POST /jsonrpc``. Two injection seams keep tests offline:

* ``process_factory(argv)`` replaces process spawning (sync or async
  factories returning a process-like object are both accepted).
* ``transport`` (an httpx async transport, e.g. ``MockTransport``) replaces
  the real HTTP connection to the RPC endpoint.

The app must boot without aria2c installed: ``start()`` raises
:class:`Aria2Unavailable` when no binary can be resolved, and callers map
that to a clear 503. ``stop()`` is idempotent.
"""

from __future__ import annotations

import asyncio
import inspect
import logging
import shutil
import socket
from pathlib import Path
from typing import TYPE_CHECKING

# httpx is imported lazily in start(): the idle server must not pay its
# import cost (measured); annotations use TYPE_CHECKING only.
if TYPE_CHECKING:
    import httpx

logger = logging.getLogger(__name__)


class Aria2Unavailable(Exception):
    """aria2c binary could not be found/resolved."""


class Aria2Error(Exception):
    """aria2 returned a JSON-RPC error or an unusable response."""


def _free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as sock:
        sock.bind(("127.0.0.1", 0))
        return int(sock.getsockname()[1])


async def _maybe_await(value):
    if inspect.isawaitable(value):
        return await value
    return value


class Aria2Client:
    def __init__(
        self,
        aria2c_path: str | None = None,
        *,
        process_factory=None,
        transport: httpx.AsyncBaseTransport | None = None,
        startup_timeout: float = 5.0,
    ):
        self.aria2c_path = aria2c_path
        self._process_factory = process_factory
        self._transport = transport
        self._startup_timeout = startup_timeout
        self._proc = None
        self._http: httpx.AsyncClient | None = None
        self._rpc_url: str | None = None
        self._port: int | None = None
        self.argv: list[str] = []
        self._request_id = 0

    # --------------------------------------------------------------- helpers

    @property
    def running(self) -> bool:
        return self._proc is not None and self._http is not None

    @property
    def rpc_url(self) -> str | None:
        return self._rpc_url

    @property
    def port(self) -> int | None:
        return self._port

    def _resolve_binary(self) -> str:
        if self._process_factory is not None:
            # Spawn is faked; argv[0] is informational only.
            return self.aria2c_path or "aria2c"
        if self.aria2c_path:
            candidate = self.aria2c_path
            if "/" in candidate:
                if Path(candidate).expanduser().exists():
                    return candidate
                raise Aria2Unavailable(
                    f"aria2c is not installed at {candidate!r} "
                    "(set CIRCLEFLIX_ARIA2C_PATH or install aria2)"
                )
            resolved = shutil.which(candidate)
            if resolved:
                return resolved
            raise Aria2Unavailable(
                f"aria2c is not installed ({candidate!r} not on PATH); "
                "install aria2 to enable downloads"
            )
        resolved = shutil.which("aria2c")
        if resolved is None:
            raise Aria2Unavailable(
                "aria2c is not installed; install aria2 (e.g. `pacman -S aria2` "
                "or `apt install aria2`) to enable downloads"
            )
        return resolved

    async def _spawn(self, argv: list[str]):
        if self._process_factory is not None:
            return await _maybe_await(self._process_factory(argv))
        return await asyncio.create_subprocess_exec(
            *argv,
            stdout=asyncio.subprocess.DEVNULL,
            stderr=asyncio.subprocess.DEVNULL,
        )

    # -------------------------------------------------------------- lifecycle

    async def start(self) -> None:
        if self.running:
            return
        binary = self._resolve_binary()
        self._port = _free_port()
        self.argv = [
            binary,
            "--enable-rpc",
            f"--rpc-listen-port={self._port}",
            # NOTE: the brief's "--rpc-listen-all-addr=false" is not a real
            # aria2 flag (1.37 exits on it); "--rpc-listen-all=false" is
            # the loopback-only spelling. Verified against the real binary.
            "--rpc-listen-all=false",
            "-x8",
            "-s8",
            "--max-connection-per-server=8",
            "--continue=true",
        ]
        self._rpc_url = f"http://127.0.0.1:{self._port}/jsonrpc"
        self._proc = await self._spawn(self.argv)
        import httpx  # lazy: see TYPE_CHECKING note above

        # Explicit 5s request timeout (httpx's implicit default made
        # explicit): bounds every RPC, including the startup probe.
        self._http = (
            httpx.AsyncClient(transport=self._transport, timeout=5.0)
            if self._transport
            else httpx.AsyncClient(timeout=5.0)
        )
        try:
            await self._wait_until_ready()
        except Exception:
            await self._terminate_process()
            await self._close_http()
            raise

    async def _wait_until_ready(self) -> None:
        loop = asyncio.get_running_loop()
        deadline = loop.time() + self._startup_timeout
        last_exc: Exception | None = None
        while loop.time() < deadline:
            try:
                await self._rpc("aria2.getVersion", [], _allow_not_ready=True)
                return
            except Exception as exc:  # noqa: BLE001 - connect refused until up
                last_exc = exc
                await asyncio.sleep(0.05)
        raise Aria2Error(f"aria2c RPC did not become ready: {last_exc}")

    async def _terminate_process(self) -> None:
        proc, self._proc = self._proc, None
        if proc is None:
            return
        try:
            terminate = getattr(proc, "terminate", None)
            if terminate is not None:
                await _maybe_await(terminate())
            wait = getattr(proc, "wait", None)
            if wait is not None:
                await asyncio.wait_for(_maybe_await(wait()), timeout=5)
                return
        except Exception:  # noqa: BLE001
            pass
        kill = getattr(proc, "kill", None)
        if kill is not None:
            try:
                await _maybe_await(kill())
            except Exception:  # noqa: BLE001
                pass

    async def _close_http(self) -> None:
        http, self._http = self._http, None
        if http is not None:
            await http.aclose()

    async def stop(self) -> None:
        """RPC shutdown, then terminate the process. Idempotent."""
        if self._http is not None and self._proc is not None:
            try:
                await self._rpc("aria2.shutdown", [], _allow_not_ready=True)
            except Exception:  # noqa: BLE001 - process may already be gone
                logger.debug("aria2 shutdown RPC failed", exc_info=True)
        await self._close_http()
        await self._terminate_process()

    # ------------------------------------------------------------------- RPC

    async def _rpc(self, method: str, params: list, *, _allow_not_ready: bool = False):
        if self._http is None or self._rpc_url is None:
            raise Aria2Error("aria2c client is not started")
        self._request_id += 1
        body = {
            "jsonrpc": "2.0",
            "id": self._request_id,
            "method": method,
            "params": params,
        }
        response = await self._http.post(self._rpc_url, json=body)
        response.raise_for_status()
        payload = response.json()
        if "error" in payload and payload["error"] is not None:
            error = payload["error"]
            message = (
                error.get("message", "aria2 RPC error")
                if isinstance(error, dict)
                else str(error)
            )
            raise Aria2Error(str(message))
        return payload.get("result")

    async def add_uri(
        self,
        url: str,
        dest_dir: str | Path,
        filename: str,
        extra_options: dict[str, str] | None = None,
    ) -> str:
        options = {"dir": str(dest_dir), "out": filename}
        if extra_options:
            options.update(extra_options)
        result = await self._rpc("aria2.addUri", [[url], options])
        return str(result)

    async def pause(self, gid: str) -> None:
        await self._rpc("aria2.pause", [gid])

    async def unpause(self, gid: str) -> None:
        await self._rpc("aria2.unpause", [gid])

    async def remove(self, gid: str) -> None:
        await self._rpc("aria2.remove", [gid])

    async def pause_all(self) -> None:
        """aria2.pauseAll: pause every download in the running engine."""
        await self._rpc("aria2.pauseAll", [])

    async def unpause_all(self) -> None:
        """aria2.unpauseAll: unpause every paused download in the engine.

        Exposed for completeness; the worker's resume-all deliberately
        does NOT call this (it would ignore the concurrency gate) and
        instead makes paused jobs eligible through the scheduler.
        """
        await self._rpc("aria2.unpauseAll", [])

    async def change_global_option(self, options: dict[str, str]) -> None:
        await self._rpc("aria2.changeGlobalOption", [dict(options)])

    async def status(self, gid: str) -> dict:
        """tellStatus, lightly normalized (aria2 types -> Python types).

        Returns ``{status, completed, total, downloadSpeed, error,
        error_code}`` where ``total`` is ``None`` when aria2 reports 0
        (unknown) and ``error_code`` is the aria2 errorCode int or
        ``None``. Translation to DB/API field names happens in the
        worker (the code itself is never persisted or exposed).
        """
        result = await self._rpc(
            "aria2.tellStatus",
            [
                gid,
                [
                    "status",
                    "totalLength",
                    "completedLength",
                    "downloadSpeed",
                    "errorMessage",
                    "errorCode",
                ],
            ],
        )
        if not isinstance(result, dict):
            raise Aria2Error(f"unexpected tellStatus result for {gid}: {result!r}")

        def _int(value, default=0) -> int:
            try:
                return int(value)
            except (TypeError, ValueError):
                return default

        total = _int(result.get("totalLength"), 0)
        error_code = _int(result.get("errorCode"), 0)
        return {
            "status": str(result.get("status", "")),
            "completed": _int(result.get("completedLength"), 0),
            "total": total if total > 0 else None,
            "downloadSpeed": _int(result.get("downloadSpeed"), 0),
            "error": result.get("errorMessage") or None,
            "error_code": error_code if error_code > 0 else None,
        }
