import ipaddress
import logging
import os
import sys
from contextlib import asynccontextmanager
from pathlib import Path
from urllib.parse import urlsplit

import uvicorn
from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import FileResponse, JSONResponse
from fastapi.staticfiles import StaticFiles

from app import models  # noqa: F401 - ensure models register before init_db
from app.api.downloads import router as downloads_router
from app.api.imports import router as imports_router
from app.api.library import router as library_router
from app.api.playback import router as playback_router
from app.api.settings import router as settings_router
from app.api.sources import router as sources_router
from app.api.streaming import StreamSessionManager
from app.api.streaming import router as streaming_router
from app.api.sources import search_router as unified_search_router
from app.config import PROJECT_ROOT, Settings, resolved_bind_address
from app.db import init_db
from app.downloads.worker import DownloadWorker
from app.playback import PlaybackService
from app.schemas import HealthResponse
from app.update_check import schedule_startup_check

FRONTEND_DIST = PROJECT_ROOT / "frontend" / "dist"
_PACKAGED_STATIC = Path(__file__).resolve().parent / "_static"


def _resolve_frontend_dist() -> Path | None:
    """Frontend build location: dev `frontend/dist` wins when present
    (a fresh npm build), otherwise the copy packaged into the wheel at
    `app/_static` (see packaging/build-wheel.sh)."""
    if FRONTEND_DIST.is_dir():
        return FRONTEND_DIST
    if _PACKAGED_STATIC.is_dir():
        return _PACKAGED_STATIC
    return None


logger = logging.getLogger(__name__)

LAN_WARNING = (
    "WARNING: CircleFlix LAN mode enabled: binding 0.0.0.0 - "
    "anyone on your network can use this app (no auth in v1)."
)

_MUTATING_METHODS = {"POST", "PUT", "PATCH", "DELETE"}
_PRIVATE_LAN_NETWORKS = (
    ipaddress.ip_network("10.0.0.0/8"),
    ipaddress.ip_network("172.16.0.0/12"),
    ipaddress.ip_network("192.168.0.0/16"),
)


def _hostname_of(netloc_or_host: str) -> str:
    """Lowercased hostname from a netloc/Host value ('' when unparseable)."""
    value = (netloc_or_host or "").strip()
    if not value:
        return ""
    try:
        host = urlsplit(f"//{value}").hostname or ""
    except ValueError:
        return ""
    return host.rstrip(".").lower()


def _is_loopback_hostname(hostname: str) -> bool:
    if hostname in {"localhost", "testserver"}:
        return True
    try:
        return ipaddress.ip_address(hostname).is_loopback
    except ValueError:
        return False


def _is_allowed_hostname(hostname: str, *, lan: bool) -> bool:
    if _is_loopback_hostname(hostname):
        return True
    if not lan:
        return False
    try:
        addr = ipaddress.ip_address(hostname)
    except ValueError:
        return False
    return any(addr in net for net in _PRIVATE_LAN_NETWORKS)


def _origin_allowed(origin: str, host: str, *, lan: bool) -> bool:
    """Guard for mutating requests carrying an Origin header.

    Allowed iff the Origin hostname and the Host hostname are each in the
    allowed set (loopback/testserver always; private-literal IPs only in
    LAN mode) AND (Origin netloc == Host netloc, or both are loopback-class
    hosts on any port — the Vite dev-proxy shape).
    """
    origin_value = (origin or "").strip()
    if "://" in origin_value:
        origin_split = urlsplit(origin_value)
        origin_netloc = origin_split.netloc
        origin_host = (origin_split.hostname or "").rstrip(".").lower()
    else:
        origin_netloc = origin_value
        origin_host = _hostname_of(origin_value)
    host_value = (host or "").strip()
    host_host = _hostname_of(host_value)
    if not origin_host or not host_host:
        return False
    if not _is_allowed_hostname(origin_host, lan=lan):
        return False
    if not _is_allowed_hostname(host_host, lan=lan):
        return False
    if origin_netloc.lower() == host_value.lower():
        return True
    return _is_loopback_hostname(origin_host) and _is_loopback_hostname(host_host)


def create_app(settings: Settings | None = None) -> FastAPI:
    resolved = settings if settings is not None else Settings()

    @asynccontextmanager
    async def lifespan(app: FastAPI):
        if resolved.lan:
            logger.warning(LAN_WARNING)
        init_db(resolved)
        # Look the worker up on app.state at startup so tests that swap in
        # a fake-backed worker before entering the app are honored.
        worker = app.state.download_worker
        # Same lookup-at-startup convention as the worker so tests that
        # swap in a fake-backed service before entering the app are honored.
        playback = getattr(app.state, "playback", None)
        # Weekly update check: fire-and-forget task (never delays startup,
        # failures logged inside the task). Fetcher seam looked up on
        # app.state at startup like the worker/playback above.
        try:
            schedule_startup_check(
                resolved,
                fetcher=getattr(app.state, "update_check_fetcher", None),
            )
        except Exception:  # noqa: BLE001 - update check must never block startup
            logger.warning("update-check scheduling failed", exc_info=True)
        await worker.start()
        try:
            yield
        finally:
            stream_sessions = getattr(app.state, "stream_sessions", None)
            if stream_sessions is not None:
                try:
                    await stream_sessions.shutdown()
                except Exception:  # noqa: BLE001 - shutdown never blocks teardown
                    logger.warning("stream shutdown failed", exc_info=True)
            if playback is not None:
                try:
                    await playback.shutdown()
                except Exception:  # noqa: BLE001 - shutdown never blocks teardown
                    logger.warning("playback shutdown failed", exc_info=True)
            await worker.stop()

    app = FastAPI(title="CircleFlix", lifespan=lifespan)
    app.state.settings = resolved
    # Constructed but not started here: the worker task starts in lifespan
    # and aria2c itself is lazily spawned on the first job (the app boots
    # fine when aria2c is not installed).
    app.state.download_worker = DownloadWorker(resolved)

    def _playback_episode_watched(episode_id: int) -> None:
        """Keep-next hook for playback finalization: when a tracked
        session marks an episode watched (>=92%), best-effort enqueue
        the next episode via the shared auto-next service. The worker
        is looked up on app.state at call time (same convention as
        lifespan) so a swapped-in worker is honored. Never raises —
        PlaybackService also guards the callback, this is belt-and-
        braces for direct callers."""
        try:
            from app.db import get_session_factory
            from app.downloads.auto_next import maybe_enqueue_next_episode

            worker = app.state.download_worker
            hook_session = get_session_factory(resolved)()
            try:
                episode = hook_session.get(models.Episode, episode_id)
                title = (
                    hook_session.get(models.Title, episode.title_id)
                    if episode is not None
                    else None
                )
                new_job_id = (
                    maybe_enqueue_next_episode(
                        hook_session, title, worker=worker, settings=resolved
                    )
                    if title is not None
                    else None
                )
            finally:
                hook_session.close()
            if new_job_id is not None:
                worker.schedule_job_ids_sync([new_job_id])
        except Exception:  # noqa: BLE001 - keep-next is best-effort
            logger.warning(
                "playback keep-next enqueue failed for episode %s",
                episode_id,
                exc_info=True,
            )

    # Constructed but not started here: playback sessions are spawned
    # per-request by the playback routes; shutdown happens in lifespan.
    app.state.playback = PlaybackService(
        resolved, on_episode_watched=_playback_episode_watched
    )
    # Built-in player remux children/cache (one per episode), swept and
    # reaped in lifespan; cache dir derives from resolved state_dir.
    app.state.stream_sessions = StreamSessionManager(
        cache_dir=Path(resolved.state_dir) / "stream-cache"
    )
    # Injectable update-check fetcher seam (None -> GitHub fetch in
    # app.update_check); startup/tests may swap in a fake before entering
    # the app, mirroring the worker swap-in convention above.
    app.state.update_check_fetcher = None

    @app.middleware("http")
    async def validate_mutating_origin(request: Request, call_next):
        # The unauthenticated loopback API must not be drivable by a
        # browser on another origin (DNS rebinding / cross-origin simple
        # requests), including /open. No Origin -> curl/native/tests pass.
        # GET/HEAD/OPTIONS are unaffected.
        if request.method in _MUTATING_METHODS:
            origin = request.headers.get("origin")
            if origin is not None and not _origin_allowed(
                origin, request.headers.get("host", ""), lan=resolved.lan
            ):
                return JSONResponse(
                    status_code=403,
                    content={
                        "detail": (
                            "Request blocked: mutating requests with an "
                            "Origin header must come from a loopback origin "
                            "matching the Host header"
                        )
                    },
                )
        return await call_next(request)

    @app.get("/api/health", response_model=HealthResponse)
    def health() -> HealthResponse:
        return HealthResponse(status="ok", port=resolved.port)

    app.include_router(sources_router)
    app.include_router(unified_search_router)
    app.include_router(library_router)
    app.include_router(playback_router)
    app.include_router(streaming_router)
    app.include_router(downloads_router)
    app.include_router(imports_router)
    app.include_router(settings_router)

    # Poster/backdrop artwork downloaded by the metadata matcher lives in
    # <project>/data/posters and is referenced from TitleOut relpaths such
    # as "data/posters/tvmaze-1871.jpg" (frontend serves /posters/<basename>).
    posters_dir = Path(resolved.posters_dir)
    posters_dir.mkdir(parents=True, exist_ok=True)
    app.mount("/posters", StaticFiles(directory=str(posters_dir)), name="posters")

    frontend_dist = _resolve_frontend_dist()
    if frontend_dist is not None:
        assets_dir = frontend_dist / "assets"
        if assets_dir.is_dir():
            app.mount(
                "/assets",
                StaticFiles(directory=str(assets_dir)),
                name="static-assets",
            )

        @app.get("/{full_path:path}", include_in_schema=False)
        def spa_catch_all(full_path: str, request: Request):
            # SPA deep links (e.g. /title/1) have no file on disk: serve the
            # built index.html for non-API GET paths so the client router
            # can take over. API/poster misses stay real 404s.
            normalized = full_path.strip("/")
            if normalized == "api" or normalized.startswith(
                ("api/", "posters/", "assets/")
            ):
                raise HTTPException(status_code=404, detail="Not Found")
            dist = frontend_dist
            index = dist / "index.html"
            if normalized:
                candidate = (dist / normalized).resolve()
                # Only serve real files inside dist (no path traversal).
                if candidate.is_file() and candidate.is_relative_to(dist.resolve()):
                    return FileResponse(candidate)
            if index.is_file():
                return FileResponse(index, media_type="text/html")
            raise HTTPException(status_code=404, detail="Not Found")

    return app


def serve() -> None:
    """Console-script entry point (`circleflix`).

    Binds exactly as run.sh resolves it: Settings (shell env + project
    .env) decides host/port, and `--lan` flips CIRCLEFLIX_LAN before
    Settings is built, mirroring run.sh's argument handling.
    """
    if "--lan" in sys.argv[1:]:
        os.environ["CIRCLEFLIX_LAN"] = "1"
    settings = Settings()
    host, port = resolved_bind_address(settings)
    if host == "0.0.0.0":
        print(LAN_WARNING, file=sys.stderr)
    # Fresh app after any --lan env change: the module-level app below
    # was created at import time with the pre-change Settings.
    uvicorn.run(create_app(settings), host=host, port=port)


app = create_app()
