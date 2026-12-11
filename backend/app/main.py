import logging
from contextlib import asynccontextmanager
from pathlib import Path

from fastapi import FastAPI, HTTPException, Request
from fastapi.responses import FileResponse
from fastapi.staticfiles import StaticFiles

from app import models  # noqa: F401 - ensure models register before init_db
from app.api.downloads import router as downloads_router
from app.api.library import router as library_router
from app.api.sources import router as sources_router
from app.config import PROJECT_ROOT, Settings
from app.db import init_db
from app.downloads.worker import DownloadWorker
from app.schemas import HealthResponse

FRONTEND_DIST = PROJECT_ROOT / "frontend" / "dist"
POSTERS_DIR = PROJECT_ROOT / "data" / "posters"

logger = logging.getLogger(__name__)

LAN_WARNING = (
    "WARNING: CircleFlix LAN mode enabled: binding 0.0.0.0 - "
    "anyone on your network can use this app (no auth in v1)."
)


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
        await worker.start()
        try:
            yield
        finally:
            await worker.stop()

    app = FastAPI(title="CircleFlix", lifespan=lifespan)
    app.state.settings = resolved
    # Constructed but not started here: the worker task starts in lifespan
    # and aria2c itself is lazily spawned on the first job (the app boots
    # fine when aria2c is not installed).
    app.state.download_worker = DownloadWorker(resolved)

    @app.get("/api/health", response_model=HealthResponse)
    def health() -> HealthResponse:
        return HealthResponse(status="ok", port=resolved.port)

    app.include_router(sources_router)
    app.include_router(library_router)
    app.include_router(downloads_router)

    # Poster/backdrop artwork downloaded by the metadata matcher lives in
    # <project>/data/posters and is referenced from TitleOut relpaths such
    # as "data/posters/tvmaze-1871.jpg" (frontend serves /posters/<basename>).
    posters_dir = Path(POSTERS_DIR)
    posters_dir.mkdir(parents=True, exist_ok=True)
    app.mount("/posters", StaticFiles(directory=str(posters_dir)), name="posters")

    if FRONTEND_DIST.is_dir():
        assets_dir = FRONTEND_DIST / "assets"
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
            dist = Path(FRONTEND_DIST)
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


app = create_app()
