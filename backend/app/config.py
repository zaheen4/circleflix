import logging
import os
import re
import shutil
import sys
from collections.abc import Mapping
from pathlib import Path

from pydantic import AliasChoices, Field, field_validator
from pydantic_settings import (
    BaseSettings,
    PydanticBaseSettingsSource,
    SettingsConfigDict,
)
from pydantic_settings.sources import (
    DotEnvSettingsSource,
    JsonConfigSettingsSource,
)

# Dev-checkout root (location of run.sh, frontend/, .env in a repo clone).
# In an installed wheel this resolves inside site-packages and is only used
# for dev-only lookups (frontend dist fallback, legacy migration source).
PROJECT_ROOT = Path(__file__).resolve().parents[2]

logger = logging.getLogger(__name__)

_DB_PATH_ENV_VARS = ("CIRCLEFLIX_DB_PATH", "CIRCLEFLIX_DATABASE_PATH", "CIRCLEFLIX_DB")
_PORTABLE_TRUTHY = {"1", "true", "yes", "on"}


def _portable_base_dir() -> Path:
    """Base a portable install lives under: the frozen executable's
    directory when packaged frozen, else the dev checkout root."""
    if getattr(sys, "frozen", False):
        return Path(sys.executable).resolve().parent
    return PROJECT_ROOT


def _is_portable(env: Mapping[str, str], portable_base: Path | None) -> bool:
    if env.get("CIRCLEFLIX_PORTABLE", "").strip().lower() in _PORTABLE_TRUTHY:
        return True
    base = portable_base if portable_base is not None else _portable_base_dir()
    return (base / "portable.txt").is_file()


def resolve_config_dir(
    env: Mapping[str, str] | None = None,
    *,
    home: Path | None = None,
    platform_name: str | None = None,
    portable_base: Path | None = None,
) -> Path:
    """Config directory (`.env`, `settings.json`).

    Precedence: `CIRCLEFLIX_CONFIG_DIR` env override, then portable mode
    (`<base>/data`), then platform default — Windows `%APPDATA%\\CircleFlix`
    (fallback `~/AppData/Roaming/CircleFlix`), Linux
    `$XDG_CONFIG_HOME/circleflix` (fallback `~/.config/circleflix`).
    """
    env_map = os.environ if env is None else env
    override = env_map.get("CIRCLEFLIX_CONFIG_DIR")
    if override:
        return Path(override).expanduser()
    if _is_portable(env_map, portable_base):
        base = portable_base if portable_base is not None else _portable_base_dir()
        return base / "data"
    home_path = Path.home() if home is None else Path(home)
    plat = sys.platform if platform_name is None else platform_name
    if plat.startswith("win"):
        appdata = env_map.get("APPDATA")
        base = Path(appdata) if appdata else home_path / "AppData" / "Roaming"
        return base / "CircleFlix"
    xdg = env_map.get("XDG_CONFIG_HOME")
    return (Path(xdg) if xdg else home_path / ".config") / "circleflix"


def resolve_state_dir(
    env: Mapping[str, str] | None = None,
    *,
    home: Path | None = None,
    platform_name: str | None = None,
    portable_base: Path | None = None,
) -> Path:
    """State directory (database, posters, limits, caches).

    Precedence: `CIRCLEFLIX_STATE_DIR` env override, then portable mode
    (`<base>/data/state`), then platform default — Windows
    `%LOCALAPPDATA%\\CircleFlix` (fallback `~/AppData/Local/CircleFlix`),
    Linux `$XDG_STATE_HOME/circleflix` (fallback `~/.local/state/circleflix`).
    """
    env_map = os.environ if env is None else env
    override = env_map.get("CIRCLEFLIX_STATE_DIR")
    if override:
        return Path(override).expanduser()
    if _is_portable(env_map, portable_base):
        base = portable_base if portable_base is not None else _portable_base_dir()
        return base / "data" / "state"
    home_path = Path.home() if home is None else Path(home)
    plat = sys.platform if platform_name is None else platform_name
    if plat.startswith("win"):
        localappdata = env_map.get("LOCALAPPDATA")
        base = (
            Path(localappdata)
            if localappdata
            else home_path / "AppData" / "Local"
        )
        return base / "CircleFlix"
    xdg = env_map.get("XDG_STATE_HOME")
    return (Path(xdg) if xdg else home_path / ".local" / "state") / "circleflix"


def sqlite_database_url(db_path: str | Path) -> str:
    """SQLAlchemy SQLite URL for a filesystem path (POSIX or Windows).

    Backslashes are normalized to forward slashes so Windows drive-letter
    and UNC paths produce valid URLs, e.g. `C:\\x\\y.db` ->
    `sqlite:///C:/x/y.db` and `\\\\server\\share\\y.db` ->
    `sqlite:////server/share/y.db`. Absolute POSIX paths keep the
    four-slash form (`sqlite:////home/...`); relative paths stay relative
    (`sqlite:///data/y.db`). No percent-encoding: SQLAlchemy passes the
    path through to sqlite3 as-is.
    """
    raw = str(db_path)
    if raw == ":memory:":
        return "sqlite:///:memory:"
    path = raw.replace("\\", "/")
    if re.match(r"^[A-Za-z]:/", path):
        return "sqlite:///" + path
    if path.startswith("//"):
        return "sqlite:///" + path[1:]
    if path.startswith("/"):
        return "sqlite:///" + path
    return "sqlite:///" + path


class Settings(BaseSettings):
    # Sources are customised in settings_customise_sources below, which
    # resolves env_file/settings.json locations from the configured dirs at
    # construction time (model_config is static, so it cannot). Documented
    # precedence, highest first: explicit init kwargs, OS environment,
    # .env files, settings.json, field defaults.
    model_config = SettingsConfigDict(
        env_file_encoding="utf-8",
        extra="ignore",
        populate_by_name=True,
    )

    # Resolved from CIRCLEFLIX_CONFIG_DIR / portable mode / platform
    # defaults (see resolve_config_dir). The .env/settings.json *locations*
    # come from the env-resolved config dir; passing config_dir=... at init
    # changes this field but not where those files were read from.
    config_dir: Path = Field(
        default_factory=resolve_config_dir,
        validation_alias=AliasChoices("CIRCLEFLIX_CONFIG_DIR"),
    )
    # Same resolution story via CIRCLEFLIX_STATE_DIR / resolve_state_dir.
    # Note the db_path default below is derived from the env-resolved state
    # dir; a state_dir supplied only via settings.json/init does not
    # relocate the default database.
    state_dir: Path = Field(
        default_factory=resolve_state_dir,
        validation_alias=AliasChoices("CIRCLEFLIX_STATE_DIR"),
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
        default_factory=lambda: resolve_state_dir() / "circleflix.db",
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
    # Explicit player binary path/name; consumed by player discovery.
    player_path: str | None = Field(
        default=None,
        validation_alias=AliasChoices("CIRCLEFLIX_PLAYER_PATH"),
    )
    # Explicit aria2c binary (path or name); None -> shutil.which("aria2c").
    aria2c_path: str | None = Field(
        default=None,
        validation_alias=AliasChoices("CIRCLEFLIX_ARIA2C_PATH"),
    )
    # Initial download limits; download-limits.json in the state dir (when
    # present) overrides these at worker start and is the runtime source
    # of truth.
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

    @classmethod
    def settings_customise_sources(
        cls,
        settings_cls: type[BaseSettings],
        init_settings: PydanticBaseSettingsSource,
        env_settings: PydanticBaseSettingsSource,
        dotenv_settings: PydanticBaseSettingsSource,
        file_secret_settings: PydanticBaseSettingsSource,
    ) -> tuple[PydanticBaseSettingsSource, ...]:
        """Layer order: init > OS env > .env > settings.json > defaults.

        .env files are searched at `[config_dir/.env, PROJECT_ROOT/.env]`
        with config_dir winning (pydantic-settings gives later dotenv
        files precedence, hence the list order): dev checkouts keep
        honoring the repo .env, installed layouts read config_dir/.env.
        settings.json lives in config_dir; canonical keys are the env
        alias names (e.g. `CIRCLEFLIX_PORT`), field names also accepted.
        A malformed settings.json raises at startup (fail fast, no silent
        ignore). Imported lazily-typed sources are rebuilt here so file
        locations reflect env at construction time, not import time.
        An explicit `Settings(_env_file=...)` replaces the fallback chain
        (standard pydantic-settings semantics), as does any other source
        configuration the caller supplied via the passed-in sources.
        """
        config_dir = resolve_config_dir()
        if getattr(dotenv_settings, "env_file", None) is not None:
            dotenv_source: PydanticBaseSettingsSource = dotenv_settings
        else:
            dotenv_source = DotEnvSettingsSource(
                settings_cls,
                env_file=[PROJECT_ROOT / ".env", config_dir / ".env"],
                env_file_encoding="utf-8",
            )
        return (
            init_settings,
            env_settings,
            dotenv_source,
            JsonConfigSettingsSource(
                settings_cls,
                json_file=config_dir / "settings.json",
                json_file_encoding="utf-8",
            ),
            file_secret_settings,
        )

    @field_validator(
        "config_dir", "state_dir", "library_path", "db_path", mode="after"
    )
    @classmethod
    def expand_user_path(cls, value: Path) -> Path:
        return Path(value).expanduser()

    @field_validator("player", mode="after")
    @classmethod
    def normalize_player(cls, value: str) -> str:
        normalized = str(value or "auto").strip().lower()
        return normalized if normalized in {"auto", "vlc", "mpv", "none"} else "auto"

    @field_validator("aria2c_path", "player_path", mode="after")
    @classmethod
    def expand_aria2c_path(cls, value: str | None) -> str | None:
        if value is None:
            return None
        value = value.strip()
        return str(Path(value).expanduser()) if value else None

    @property
    def posters_dir(self) -> Path:
        """Single source of truth for downloaded artwork on disk."""
        return self.state_dir / "posters"

    @property
    def thumb_cache_dir(self) -> Path:
        return self.state_dir / "thumb-cache"

    @property
    def download_limits_path(self) -> Path:
        return self.state_dir / "download-limits.json"

    @property
    def host(self) -> str:
        return "0.0.0.0" if self.lan else "127.0.0.1"

    @property
    def database_url(self) -> str:
        return sqlite_database_url(self.db_path)


def migrate_legacy_state(settings: Settings) -> bool:
    """One-time copy of legacy `PROJECT_ROOT/data` state into the state dir.

    Runs at startup (`db.init_db`) before the engine opens the destination
    database. Copies (never moves/deletes) the legacy database, posters
    tree, and download-limits file — only artifacts whose destination is
    still absent, so an existing state database always wins and a second
    run is a no-op. Skipped entirely for `:memory:`, when any
    `CIRCLEFLIX_DB_PATH*` env var is set, or when `db_path` is not the
    default state-dir database (an explicit/custom location). Returns
    True only when the database itself was copied. Copy failures are
    logged and swallowed so startup proceeds on a fresh database.
    """
    dest_db = Path(settings.db_path)
    if str(dest_db) == ":memory:":
        return False
    if any(name in os.environ for name in _DB_PATH_ENV_VARS):
        return False
    if dest_db != Path(settings.state_dir) / "circleflix.db":
        return False
    legacy_db = PROJECT_ROOT / "data" / "circleflix.db"
    if dest_db.exists() or not legacy_db.is_file():
        return False
    try:
        if dest_db.resolve() == legacy_db.resolve():
            return False
        dest_db.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(legacy_db, dest_db)
        logger.info(
            "Migrated legacy database %s -> %s (original left in place)",
            legacy_db,
            dest_db,
        )
        legacy_posters = PROJECT_ROOT / "data" / "posters"
        dest_posters = Path(settings.posters_dir)
        if legacy_posters.is_dir() and not dest_posters.exists():
            shutil.copytree(legacy_posters, dest_posters)
            logger.info(
                "Migrated legacy posters %s -> %s (original left in place)",
                legacy_posters,
                dest_posters,
            )
        legacy_limits = PROJECT_ROOT / "data" / "download-limits.json"
        dest_limits = Path(settings.download_limits_path)
        if legacy_limits.is_file() and not dest_limits.exists():
            shutil.copy2(legacy_limits, dest_limits)
            logger.info(
                "Migrated legacy download limits %s -> %s "
                "(original left in place)",
                legacy_limits,
                dest_limits,
            )
    except OSError:
        logger.warning(
            "Legacy state migration failed; continuing with a fresh database",
            exc_info=True,
        )
        return False
    return True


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
