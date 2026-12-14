import logging
import os
import re
import shutil
import sqlite3
import sys
import tempfile
import time
import uuid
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
_MIGRATION_CLAIM_NAME = ".migration-claim"
_MIGRATION_CLAIM_OWNER_NAME = "owner"
# Default wait aligns with the stale threshold: a live holder heartbeats
# the claim mtime between pieces, so it never looks stale while making
# progress; a waiter gives up (fail-fast) only at the same bound.
_MIGRATION_CLAIM_WAIT_SECONDS = 120.0
_MIGRATION_CLAIM_POLL_SECONDS = 0.1
_MIGRATION_CLAIM_STALE_SECONDS = 120.0
_CLAIM_PID_RE = re.compile(r"\bpid=(\d+)")
_CLAIM_TOKEN_RE = re.compile(r"\btoken=(\S+)")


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
        base = Path(localappdata) if localappdata else home_path / "AppData" / "Local"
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
        validation_alias=AliasChoices("CIRCLEFLIX_LIBRARY", "CIRCLEFLIX_LIBRARY_PATH"),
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
    # Host player for playback sessions: auto|vlc|mpv|mpc|none.
    player: str = Field(
        default="auto",
        validation_alias=AliasChoices("CIRCLEFLIX_PLAYER"),
    )
    # Explicit player binary path/name; consumed by player discovery.
    player_path: str | None = Field(
        default=None,
        validation_alias=AliasChoices("CIRCLEFLIX_PLAYER_PATH"),
    )
    # Weekly update check (startup + manual); persisted via settings.json
    # like player_path, with CIRCLEFLIX_UPDATE_CHECK_ENABLED as env override.
    update_check_enabled: bool = Field(
        default=True,
        validation_alias=AliasChoices("CIRCLEFLIX_UPDATE_CHECK_ENABLED"),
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
        When frozen, the PROJECT_ROOT entry is skipped entirely: inside
        a bundle PROJECT_ROOT is the bundle-internal directory, and a
        `.env` shipped there by accident (dev secrets) must never be
        read — config_dir/.env is the only frozen .env source.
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
            dotenv_files = (
                [config_dir / ".env"]
                if getattr(sys, "frozen", False)
                else [PROJECT_ROOT / ".env", config_dir / ".env"]
            )
            dotenv_source = DotEnvSettingsSource(
                settings_cls,
                env_file=dotenv_files,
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

    @field_validator("config_dir", "state_dir", "library_path", "db_path", mode="after")
    @classmethod
    def expand_user_path(cls, value: Path) -> Path:
        return Path(value).expanduser()

    @field_validator("player", mode="after")
    @classmethod
    def normalize_player(cls, value: str) -> str:
        normalized = str(value or "auto").strip().lower()
        return (
            normalized
            if normalized in {"auto", "vlc", "mpv", "mpc", "none"}
            else "auto"
        )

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
    def update_check_path(self) -> Path:
        return self.state_dir / "update-check.json"

    @property
    def host(self) -> str:
        return "0.0.0.0" if self.lan else "127.0.0.1"

    @property
    def database_url(self) -> str:
        return sqlite_database_url(self.db_path)


def _fsync_path(path: Path, *, is_dir: bool = False) -> None:
    """Best-effort fsync of a file or directory (never raises)."""
    try:
        fd = os.open(path, os.O_RDONLY if is_dir else os.O_RDWR)
    except OSError:
        return
    try:
        os.fsync(fd)
    except OSError:
        pass
    finally:
        os.close(fd)


def _unique_tmp_path(dest: Path) -> Path:
    return dest.parent / f".{dest.name}.tmp-{os.getpid()}-{uuid.uuid4().hex[:12]}"


def _backup_db_atomic(legacy_db: Path, dest_db: Path) -> bool:
    """Snapshot-migrate the legacy DB via the SQLite backup API.

    The source is opened read-only and snapshotted with `backup()`, which
    yields a consistent copy including any committed-but-uncheckpointed
    WAL content (a raw file copy would lose it or tear). The snapshot
    lands in a unique temp file in the dest dir, is fsynced best-effort,
    then atomically `os.replace`d into place — a crash mid-copy leaves
    either the old state (nothing) or the complete snapshot, never a
    partial file at the dest path. Temp is always cleaned on failure.
    Returns False (no exception) only when dest appeared concurrently.
    """
    tmp = _unique_tmp_path(dest_db)
    try:
        src = sqlite3.connect(f"{legacy_db.as_uri()}?mode=ro", uri=True)
        try:
            dst = sqlite3.connect(tmp)
            try:
                src.backup(dst)
            finally:
                dst.close()
        finally:
            src.close()
        _fsync_path(tmp)
        if dest_db.exists():
            logger.info(
                "Migration dest %s appeared during copy; skipping DB piece",
                dest_db,
            )
            return False
        os.replace(tmp, dest_db)
        _fsync_path(dest_db.parent, is_dir=True)
        return True
    finally:
        tmp.unlink(missing_ok=True)


def _copy_file_atomic(src: Path, dest: Path) -> bool:
    """copy2 to a unique temp sibling, fsync best-effort, atomic replace."""
    tmp = _unique_tmp_path(dest)
    try:
        shutil.copy2(src, tmp)
        _fsync_path(tmp)
        if dest.exists():
            logger.info("Migration dest %s appeared during copy; skipping piece", dest)
            return False
        os.replace(tmp, dest)
        _fsync_path(dest.parent, is_dir=True)
        return True
    finally:
        tmp.unlink(missing_ok=True)


def _is_empty_dir(path: Path) -> bool:
    try:
        return path.is_dir() and not any(path.iterdir())
    except OSError:
        return False


def _copy_tree_atomic(src_dir: Path, dest_dir: Path, *, state_dir: Path) -> bool:
    """copytree into a temp sibling dir in the state dir, then rename.

    Same-file-system rename makes the finished tree appear atomically; a
    failure/interrupt leaves only the temp tree (cleaned here), and the
    dest stays absent so a later run retries the whole piece.

    An EMPTY dest dir is migratable (replaced): `create_app` pre-creates
    `<state>/posters` before `init_db`/migration runs at startup, so an
    exists-check alone would skip the posters piece forever. The empty
    dir is removed and the temp tree renamed into its place, all under
    the claim. A non-empty dest is user data and is always skipped.
    """
    tmp = Path(tempfile.mkdtemp(prefix=f".{dest_dir.name}.tmp-", dir=state_dir))
    moved = False
    try:
        shutil.copytree(src_dir, tmp, dirs_exist_ok=True)
        for copied in tmp.rglob("*"):
            if copied.is_file():
                _fsync_path(copied)
        _fsync_path(tmp, is_dir=True)
        if dest_dir.exists():
            if not _is_empty_dir(dest_dir):
                logger.info(
                    "Migration dest %s appeared during copy; skipping piece",
                    dest_dir,
                )
                return False
            dest_dir.rmdir()
        os.rename(tmp, dest_dir)
        moved = True
        _fsync_path(state_dir, is_dir=True)
        return True
    finally:
        if not moved:
            shutil.rmtree(tmp, ignore_errors=True)


def _pid_alive_windows(pid: int) -> bool:
    """Win32 liveness probe (never os.kill — see _pid_alive).

    OpenProcess with QUERY_LIMITED_INFORMATION: a null handle with
    ERROR_ACCESS_DENIED means the process exists (other user/integrity
    level); ERROR_INVALID_PARAMETER means no such pid. A valid handle
    is queried with GetExitCodeProcess (STILL_ACTIVE == running) and
    always closed. Any ctypes/OS failure fails safe to False.
    """
    try:
        import ctypes

        windll = getattr(ctypes, "windll", None)
        if windll is None:
            return False
        kernel32 = windll.kernel32
        PROCESS_QUERY_LIMITED_INFORMATION = 0x1000
        STILL_ACTIVE = 259
        ERROR_ACCESS_DENIED = 5
        handle = kernel32.OpenProcess(PROCESS_QUERY_LIMITED_INFORMATION, False, pid)
        if not handle:
            get_last_error = getattr(ctypes, "get_last_error", None)
            return bool(get_last_error) and get_last_error() == ERROR_ACCESS_DENIED
        try:
            exit_code = ctypes.c_ulong(0)
            if not kernel32.GetExitCodeProcess(handle, ctypes.byref(exit_code)):
                return False
            return exit_code.value == STILL_ACTIVE
        finally:
            kernel32.CloseHandle(handle)
    except Exception:  # noqa: BLE001 - a probe must never raise
        return False


def _pid_alive(pid: int) -> bool:
    """Process liveness probe.

    POSIX: os.kill(pid, 0) — no exception = alive, ProcessLookupError
    = dead, PermissionError = alive (other user's).

    Windows: os.kill must NEVER be used for this. Signal 0 there is
    CTRL_C_EVENT (signal.CTRL_C_EVENT, usable only with os.kill), so
    os.kill(pid, 0) delivers a Ctrl-C console event to the target —
    probing our own pid interrupts ourselves, and probing another
    CircleFlix instance interrupts it. Use the Win32
    OpenProcess/GetExitCodeProcess probe instead.
    """
    if pid <= 0:
        return False
    if os.name == "nt":
        return _pid_alive_windows(pid)
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    except PermissionError:
        return True
    except OSError:
        return False
    return True


def _read_claim_owner(
    claim: Path,
) -> tuple[int | None, str | None, float | None]:
    """(pid, token, age_seconds) parsed from a claim dir; any component
    is None when unavailable (missing/unparseable owner file, or the
    claim vanished mid-read). Age is by claim-dir mtime."""
    try:
        age = time.time() - claim.stat().st_mtime
    except OSError:
        return None, None, None
    try:
        text = (claim / _MIGRATION_CLAIM_OWNER_NAME).read_text(
            encoding="utf-8", errors="ignore"
        )
    except OSError:
        return None, None, age
    pid_match = _CLAIM_PID_RE.search(text)
    token_match = _CLAIM_TOKEN_RE.search(text)
    return (
        int(pid_match.group(1)) if pid_match else None,
        token_match.group(1) if token_match else None,
        age,
    )


def _touch_migration_claim(claim: Path) -> None:
    """Heartbeat: refresh claim-dir mtime so a proceeding holder never
    looks stale to waiters. Best-effort; failures are logged once here
    and otherwise ignored (staleness logic remains the backstop)."""
    try:
        os.utime(claim, None)
    except OSError:
        logger.warning("Could not heartbeat migration claim %s", claim, exc_info=True)


def _release_migration_claim(claim: Path, token: str) -> None:
    """Release the claim only if its owner token still matches ours.

    If a successor broke our (presumed stale) claim and installed its
    own, the owner file now carries a different token: leave that claim
    dir exactly as found. An unreadable owner file is likewise left
    alone (ownership unverifiable). Every decision is logged.
    """
    _pid, current_token, _age = _read_claim_owner(claim)
    if current_token is None:
        logger.warning(
            "Leaving migration claim %s in place: owner token unreadable",
            claim,
        )
        return
    if current_token != token:
        logger.info(
            "Leaving migration claim %s in place: owned by a successor "
            "migrator (token mismatch)",
            claim,
        )
        return
    shutil.rmtree(claim, ignore_errors=True)
    if claim.exists():
        logger.warning("Migration claim %s could not be fully removed", claim)
    else:
        logger.info("Released migration claim %s", claim)


def _acquire_migration_claim(
    state_dir: Path, *, wait_seconds: float | None = None
) -> tuple[Path, str] | None:
    """Claim exclusive migration rights via atomic `os.mkdir` + owner token.

    Two first-launches racing (e.g. systemd unit + manual launch during
    upgrade) must not interleave dest writes, and a second process must
    not open the destination DB while the migrator is still copying it —
    SQLite locking only engages after `get_engine`, past the racy window.
    `os.mkdir` is atomic, so exactly one racer wins; the winner writes
    `owner` (`pid=<pid> token=<uuid4hex>`) and heartbeats the claim dir
    mtime between pieces, and releases only on token match (see
    `_release_migration_claim`).

    Losers poll every 0.1s up to `wait_seconds` (default
    `_MIGRATION_CLAIM_WAIT_SECONDS`, aligned with the 120s stale
    threshold), then recheck destinations under their own claim and skip
    pieces that now exist. A claim is broken as stale only when it is
    older than the stale threshold *and* its owner pid is dead (or
    missing/unparseable, judged by mtime alone); a claim that cannot
    be removed after bounded break attempts also raises rather than
    looping forever. If the wait expires
    with a provably live holder, RuntimeError is raised: starting anyway
    would create a fresh dest DB the holder then silently discards its
    snapshot against, diverging state forever — the startup abort is
    intentional. Returns (claim_dir, token) when acquired, or None when
    the claim could not be created for reasons other than a live holder.
    """
    claim = state_dir / _MIGRATION_CLAIM_NAME
    wait = _MIGRATION_CLAIM_WAIT_SECONDS if wait_seconds is None else wait_seconds
    deadline = time.monotonic() + wait
    # Bounded break attempts: breaking a stale/expired claim whose
    # removal keeps failing (e.g. Windows handle contention from the
    # very polling done here) must terminate in RuntimeError, never
    # loop forever re-attempting the same rmtree past the deadline.
    break_attempts = 0
    while True:
        try:
            os.mkdir(claim)
        except FileExistsError:
            pid, _token, age = _read_claim_owner(claim)
            if age is None:
                # Vanished mid-read (holder released): retry the mkdir,
                # but still honor the deadline on repeated churn.
                if time.monotonic() >= deadline:
                    logger.warning(
                        "Migration claim %s kept vanishing; skipping "
                        "migration this launch for lack of a claim",
                        claim,
                    )
                    return None
                time.sleep(_MIGRATION_CLAIM_POLL_SECONDS)
                continue
            holder_alive = pid is not None and _pid_alive(pid)
            past_deadline = time.monotonic() >= deadline
            if past_deadline and holder_alive:
                raise RuntimeError(
                    "another CircleFlix instance is migrating state "
                    f"(claim {claim} held by pid {pid}); refusing to "
                    "start against possibly-incomplete migrated state"
                ) from None
            stale_breakable = age > _MIGRATION_CLAIM_STALE_SECONDS and not holder_alive
            if stale_breakable or past_deadline:
                break_attempts += 1
                if break_attempts > 3:
                    raise RuntimeError(
                        "another CircleFlix instance is migrating state "
                        f"(migration claim {claim} could not be acquired "
                        "or removed); refusing to start against "
                        "possibly-incomplete migrated state"
                    ) from None
                logger.warning(
                    "Breaking migration claim %s (age %.0fs, owner pid=%s "
                    "not alive, attempt %s)",
                    claim,
                    age,
                    pid,
                    break_attempts,
                )
                shutil.rmtree(claim, ignore_errors=True)
                if claim.exists():
                    time.sleep(_MIGRATION_CLAIM_POLL_SECONDS)
                continue
            time.sleep(_MIGRATION_CLAIM_POLL_SECONDS)
            continue
        except OSError:
            logger.warning(
                "Could not create migration claim %s; skipping migration",
                claim,
                exc_info=True,
            )
            return None
        token = uuid.uuid4().hex
        try:
            owner_path = claim / _MIGRATION_CLAIM_OWNER_NAME
            owner_path.write_text(
                f"pid={os.getpid()} token={token}\n", encoding="utf-8"
            )
            _fsync_path(owner_path)
            _fsync_path(claim, is_dir=True)
        except OSError:
            logger.warning(
                "Could not write migration claim owner in %s; abandoning claim",
                claim,
                exc_info=True,
            )
            shutil.rmtree(claim, ignore_errors=True)
            return None
        logger.info("Claimed migration lock %s (pid=%s)", claim, os.getpid())
        return claim, token


def migrate_legacy_state(
    settings: Settings, *, claim_wait_seconds: float | None = None
) -> bool:
    """One-time copy of legacy `PROJECT_ROOT/data` state into the state dir.

    Runs at startup (`db.init_db`) before the engine opens the destination
    database. Copies (never moves/deletes) the legacy database (via the
    SQLite backup API, so WAL content is snapshotted consistently), the
    posters and thumb-cache trees, and the download-limits file — only
    pieces whose destination is still absent or (trees) an empty dir
    pre-created by app construction, each via a temp sibling +
    atomic rename/replace under an exclusive, heartbeat-refreshed claim
    (see `_acquire_migration_claim`). A failed piece cleans its temp,
    logs, and does not block the others or startup; with the dest truly
    absent a later launch retries it. Skipped entirely for `:memory:`,
    when any `CIRCLEFLIX_DB_PATH*` env var is set, or when `db_path` is
    not the default state-dir database (an explicit/custom location).
    Returns True only when the database itself was migrated by this call.

    Raises RuntimeError when another live instance holds the migration
    claim past `claim_wait_seconds` (default: the stale threshold). The
    startup abort is intentional: proceeding would create a fresh dest
    DB that the holder's snapshot then silently discards against,
    diverging migrated state forever. Because this hook runs before the
    engine opens anything, aborting here creates no dest DB at all.
    """
    dest_db = Path(settings.db_path)
    if str(dest_db) == ":memory:":
        return False
    if any(name in os.environ for name in _DB_PATH_ENV_VARS):
        return False
    state_dir = Path(settings.state_dir)
    if dest_db != state_dir / "circleflix.db":
        return False
    legacy_data = PROJECT_ROOT / "data"
    legacy_db = legacy_data / "circleflix.db"
    if dest_db.exists() or not legacy_db.is_file():
        return False
    if dest_db.resolve() == legacy_db.resolve():
        return False
    try:
        state_dir.mkdir(parents=True, exist_ok=True)
    except OSError:
        logger.warning(
            "Legacy state migration failed; continuing with a fresh database",
            exc_info=True,
        )
        return False
    acquired = _acquire_migration_claim(state_dir, wait_seconds=claim_wait_seconds)
    if acquired is None:
        return False
    claim, claim_token = acquired
    migrated_db = False
    try:
        pieces: list[tuple[str, Path, Path, str]] = [
            (
                "posters",
                legacy_data / "posters",
                Path(settings.posters_dir),
                "tree",
            ),
            (
                "thumb-cache",
                legacy_data / "thumb-cache",
                Path(settings.thumb_cache_dir),
                "tree",
            ),
            (
                "download limits",
                legacy_data / "download-limits.json",
                Path(settings.download_limits_path),
                "file",
            ),
        ]
        if not dest_db.exists():
            try:
                if _backup_db_atomic(legacy_db, dest_db):
                    migrated_db = True
                    logger.info(
                        "Migrated legacy database %s -> %s (original left in place)",
                        legacy_db,
                        dest_db,
                    )
            except Exception:  # noqa: BLE001 - piece failure must not block startup
                logger.warning(
                    "Legacy database migration failed; dest left absent "
                    "for a later retry",
                    exc_info=True,
                )
        for label, legacy_piece, dest_piece, kind in pieces:
            # Heartbeat between pieces (DB copy above counts as the first
            # piece boundary): a slow tree copy must not look stale.
            _touch_migration_claim(claim)
            # Empty dirs are migratable (pre-created by create_app before
            # init_db); non-empty dests and existing files are skipped.
            if dest_piece.exists() and not _is_empty_dir(dest_piece):
                continue
            if kind == "tree" and not legacy_piece.is_dir():
                continue
            if kind == "file" and not legacy_piece.is_file():
                continue
            try:
                copied = (
                    _copy_tree_atomic(legacy_piece, dest_piece, state_dir=state_dir)
                    if kind == "tree"
                    else _copy_file_atomic(legacy_piece, dest_piece)
                )
            except Exception:  # noqa: BLE001 - piece failure must not block startup
                logger.warning(
                    "Legacy %s migration failed; dest left absent for a later retry",
                    label,
                    exc_info=True,
                )
                continue
            if copied:
                logger.info(
                    "Migrated legacy %s %s -> %s (original left in place)",
                    label,
                    legacy_piece,
                    dest_piece,
                )
    finally:
        _release_migration_claim(claim, claim_token)
    return migrated_db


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
