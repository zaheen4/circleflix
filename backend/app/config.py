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

    @field_validator("library_path", "db_path", mode="after")
    @classmethod
    def expand_user_path(cls, value: Path) -> Path:
        return Path(value).expanduser()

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
