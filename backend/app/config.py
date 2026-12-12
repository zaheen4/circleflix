from pathlib import Path

from pydantic import AliasChoices, Field, field_validator
from pydantic_settings import BaseSettings, SettingsConfigDict

PROJECT_ROOT = Path(__file__).resolve().parents[2]


class Settings(BaseSettings):
    model_config = SettingsConfigDict(
        env_file=str(PROJECT_ROOT / ".env"),
        env_file_encoding="utf-8",
        extra="ignore",
        populate_by_name=True,
    )

    port: int = Field(
        default=18765,
        validation_alias=AliasChoices("CIRCLEFLIX_PORT"),
    )
    library_path: Path = Field(
        default_factory=lambda: Path.home() / "Videos" / "CircleLibrary",
        validation_alias=AliasChoices(
            "CIRCLEFLIX_LIBRARY", "CIRCLEFLIX_LIBRARY_PATH"
        ),
    )
    tmdb_api_key: str | None = Field(
        default=None,
        validation_alias=AliasChoices("CIRCLEFLIX_TMDB_API_KEY", "TMDB_API_KEY"),
    )
    lan: bool = Field(
        default=False,
        validation_alias=AliasChoices("CIRCLEFLIX_LAN"),
    )
    db_path: Path = Field(
        default_factory=lambda: PROJECT_ROOT / "data" / "circleflix.db",
        validation_alias=AliasChoices(
            "CIRCLEFLIX_DB_PATH", "CIRCLEFLIX_DATABASE_PATH", "CIRCLEFLIX_DB"
        ),
    )
    pause_on_low_battery: bool = Field(
        default=True,
        validation_alias=AliasChoices("CIRCLEFLIX_PAUSE_ON_LOW_BATTERY"),
    )
    # Host player for playback sessions: auto|vlc|mpv|none.
    player: str = Field(
        default="auto",
        validation_alias=AliasChoices("CIRCLEFLIX_PLAYER"),
    )
    # Explicit aria2c binary (path or name); None -> shutil.which("aria2c").
    aria2c_path: str | None = Field(
        default=None,
        validation_alias=AliasChoices("CIRCLEFLIX_ARIA2C_PATH"),
    )
    # Initial download limits; data/download-limits.json (when present)
    # overrides these at worker start and is the runtime source of truth.
    max_download_kbps: int = Field(
        default=0,
        ge=0,
        validation_alias=AliasChoices("CIRCLEFLIX_MAX_DOWNLOAD_KBPS"),
    )
    max_concurrent_downloads: int = Field(
        default=1,
        ge=1,
        le=4,
        validation_alias=AliasChoices("CIRCLEFLIX_MAX_CONCURRENT_DOWNLOADS"),
    )
    max_connections_per_file: int = Field(
        default=8,
        ge=1,
        le=16,
        validation_alias=AliasChoices("CIRCLEFLIX_DOWNLOAD_CONNECTIONS_PER_FILE"),
    )

    @field_validator("library_path", "db_path", mode="after")
    @classmethod
    def expand_user_path(cls, value: Path) -> Path:
        return Path(value).expanduser()

    @field_validator("player", mode="after")
    @classmethod
    def normalize_player(cls, value: str) -> str:
        normalized = str(value or "auto").strip().lower()
        return normalized if normalized in {"auto", "vlc", "mpv", "none"} else "auto"

    @field_validator("aria2c_path", mode="after")
    @classmethod
    def expand_aria2c_path(cls, value: str | None) -> str | None:
        if value is None:
            return None
        value = value.strip()
        return str(Path(value).expanduser()) if value else None

    @property
    def posters_dir(self) -> Path:
        """Single source of truth for downloaded artwork on disk."""
        return PROJECT_ROOT / "data" / "posters"

    @property
    def host(self) -> str:
        return "0.0.0.0" if self.lan else "127.0.0.1"

    @property
    def database_url(self) -> str:
        if str(self.db_path) == ":memory:":
            return "sqlite:///:memory:"
        return f"sqlite:///{self.db_path.expanduser()}"


def resolved_bind_address(
    settings: Settings | None = None,
) -> tuple[str, int]:
    """Single source of truth for the bind host/port.

    Used by run.sh (`python -m app.config`) so the bound address always
    equals what Settings resolves, including values from the project .env.
    """
    resolved = settings if settings is not None else Settings()
    return resolved.host, resolved.port


if __name__ == "__main__":
    _host, _port = resolved_bind_address()
    print(f"{_host} {_port}")
