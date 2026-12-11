import logging
from contextlib import asynccontextmanager

from fastapi import FastAPI
from fastapi.staticfiles import StaticFiles

from app import models  # noqa: F401 - ensure models register before init_db
from app.config import PROJECT_ROOT, Settings
from app.db import init_db
from app.schemas import HealthResponse

FRONTEND_DIST = PROJECT_ROOT / "frontend" / "dist"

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
        yield

    app = FastAPI(title="CircleFlix", lifespan=lifespan)
    app.state.settings = resolved

    @app.get("/api/health", response_model=HealthResponse)
    def health() -> HealthResponse:
        return HealthResponse(status="ok", port=resolved.port)

    if FRONTEND_DIST.is_dir():
        app.mount("/", StaticFiles(directory=str(FRONTEND_DIST), html=True), name="static")

    return app


app = create_app()
