"""Platform config/state dirs, settings layering (init > env > .env >
settings.json > defaults), legacy migration, and sqlite URL building."""

import json
import os
import shutil
import sqlite3
import sys
import threading
import time
from pathlib import Path

import pytest

from app.config import (
    PROJECT_ROOT,
    Settings,
    _acquire_migration_claim,
    _pid_alive,
    _portable_base_dir,
    _release_migration_claim,
    migrate_legacy_state,
    resolve_config_dir,
    resolve_state_dir,
    sqlite_database_url,
)

HOME = "/home/tester"


# ------------------------------------------------------------------ dir resolution


def test_linux_dirs_respect_xdg_when_set():
    env = {"XDG_CONFIG_HOME": "/xdg/cfg", "XDG_STATE_HOME": "/xdg/state"}
    assert resolve_config_dir(env, home=HOME, platform_name="linux") == (
        Path("/xdg/cfg/circleflix")
    )
    assert resolve_state_dir(env, home=HOME, platform_name="linux") == (
        Path("/xdg/state/circleflix")
    )


def test_linux_dirs_fall_back_to_home():
    assert resolve_config_dir({}, home=HOME, platform_name="linux") == (
        Path(HOME) / ".config" / "circleflix"
    )
    assert resolve_state_dir({}, home=HOME, platform_name="linux") == (
        Path(HOME) / ".local" / "state" / "circleflix"
    )


def test_windows_dirs_use_appdata_env():
    env = {
        "APPDATA": r"C:\Users\tester\AppData\Roaming",
        "LOCALAPPDATA": r"C:\Users\tester\AppData\Local",
    }
    config_dir = resolve_config_dir(env, home=r"C:\Users\tester", platform_name="win32")
    state_dir = resolve_state_dir(env, home=r"C:\Users\tester", platform_name="win32")
    assert str(config_dir).replace("\\", "/").endswith("AppData/Roaming/CircleFlix")
    assert str(state_dir).replace("\\", "/").endswith("AppData/Local/CircleFlix")


def test_windows_dirs_fall_back_to_home_appdata():
    home = Path("/home/tester")
    assert resolve_config_dir({}, home=home, platform_name="win32") == (
        home / "AppData" / "Roaming" / "CircleFlix"
    )
    assert resolve_state_dir({}, home=home, platform_name="win32") == (
        home / "AppData" / "Local" / "CircleFlix"
    )


def test_env_overrides_beat_portable_and_platform(tmp_path):
    base = tmp_path / "base"
    base.mkdir()
    (base / "portable.txt").write_text("", encoding="utf-8")
    env = {
        "CIRCLEFLIX_CONFIG_DIR": "/custom/config",
        "CIRCLEFLIX_STATE_DIR": "/custom/state",
        "CIRCLEFLIX_PORTABLE": "1",
    }
    assert resolve_config_dir(
        env, home=HOME, platform_name="linux", portable_base=base
    ) == (Path("/custom/config"))
    assert resolve_state_dir(
        env, home=HOME, platform_name="linux", portable_base=base
    ) == (Path("/custom/state"))


def test_portable_mode_via_env_and_marker(tmp_path):
    base = tmp_path / "usb"
    base.mkdir()

    env_on = {"CIRCLEFLIX_PORTABLE": "1"}
    assert resolve_config_dir(env_on, portable_base=base) == base / "data"
    assert resolve_state_dir(env_on, portable_base=base) == base / "data" / "state"

    env_off = {"CIRCLEFLIX_PORTABLE": "0"}
    assert resolve_config_dir(
        env_off, home=HOME, platform_name="linux", portable_base=base
    ) == (Path(HOME) / ".config" / "circleflix")

    (base / "portable.txt").write_text("", encoding="utf-8")
    assert resolve_config_dir({}, portable_base=base) == base / "data"
    assert resolve_state_dir({}, portable_base=base) == base / "data" / "state"


def test_settings_dirs_from_env_and_derived_defaults(tmp_path, monkeypatch):
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(tmp_path / "cfg"))
    monkeypatch.setenv("CIRCLEFLIX_STATE_DIR", str(tmp_path / "state"))
    monkeypatch.delenv("CIRCLEFLIX_DB_PATH", raising=False)

    settings = Settings()

    assert settings.config_dir == tmp_path / "cfg"
    assert settings.state_dir == tmp_path / "state"
    assert settings.db_path == tmp_path / "state" / "circleflix.db"
    assert settings.posters_dir == tmp_path / "state" / "posters"
    assert settings.thumb_cache_dir == tmp_path / "state" / "thumb-cache"
    assert settings.download_limits_path == (
        tmp_path / "state" / "download-limits.json"
    )


def test_settings_dirs_init_override(tmp_path):
    settings = Settings(config_dir=tmp_path / "cfg2", state_dir=tmp_path / "state2")
    assert settings.config_dir == tmp_path / "cfg2"
    assert settings.state_dir == tmp_path / "state2"


def test_portable_env_settings_dirs(tmp_path, monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_CONFIG_DIR", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_STATE_DIR", raising=False)
    monkeypatch.setenv("CIRCLEFLIX_PORTABLE", "1")

    settings = Settings()

    assert settings.config_dir == PROJECT_ROOT / "data"
    assert settings.state_dir == PROJECT_ROOT / "data" / "state"


# ------------------------------------------------------------------ settings layering


def test_settings_json_below_env_above_defaults(tmp_path, monkeypatch):
    config_dir = tmp_path / "cfg"
    config_dir.mkdir()
    (config_dir / "settings.json").write_text(
        json.dumps({"CIRCLEFLIX_PORT": 21001, "CIRCLEFLIX_PLAYER": "vlc"}),
        encoding="utf-8",
    )
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(config_dir))
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)

    from_json = Settings()
    assert from_json.port == 21001
    assert from_json.player == "vlc"

    monkeypatch.setenv("CIRCLEFLIX_PORT", "21002")
    assert Settings().port == 21002

    assert Settings(port=21003).port == 21003


def test_settings_json_alias_key_wins_over_field_name(tmp_path, monkeypatch):
    config_dir = tmp_path / "cfg"
    config_dir.mkdir()
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(config_dir))
    monkeypatch.delenv("CIRCLEFLIX_PLAYER_PATH", raising=False)

    (config_dir / "settings.json").write_text(
        json.dumps(
            {
                "player_path": "/opt/from-name",
                "CIRCLEFLIX_PLAYER_PATH": "/opt/from-alias",
            }
        ),
        encoding="utf-8",
    )
    assert Path(Settings().player_path) == Path("/opt/from-alias")

    (config_dir / "settings.json").write_text(
        json.dumps({"player_path": "  /opt/from-name  "}), encoding="utf-8"
    )
    assert Path(Settings().player_path) == Path("/opt/from-name")


def test_dotenv_config_dir_wins_over_project_fallback(tmp_path, monkeypatch):
    project_env = PROJECT_ROOT / ".env"
    if project_env.exists():
        pytest.skip("dev checkout .env present; refusing to clobber it")
    config_dir = tmp_path / "cfg"
    config_dir.mkdir()
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(config_dir))
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    try:
        project_env.write_text("CIRCLEFLIX_PORT=21011\n", encoding="utf-8")
        (config_dir / ".env").write_text("CIRCLEFLIX_PORT=21010\n", encoding="utf-8")
        assert Settings().port == 21010

        (config_dir / ".env").unlink()
        assert Settings().port == 21011
    finally:
        project_env.unlink(missing_ok=True)


def test_player_path_normalization(tmp_path):
    expanded = Settings(player_path="  ~/bin/player  ")
    assert expanded.player_path == str(Path("~/bin/player").expanduser())
    assert Settings(player_path="   ").player_path is None
    assert Settings(player_path="").player_path is None


# ------------------------------------------------------------------ migration


def _legacy_layout(tmp_path, monkeypatch):
    legacy_root = tmp_path / "legacy"
    data = legacy_root / "data"
    posters = data / "posters"
    posters.mkdir(parents=True)
    # A real sqlite database: migration snapshots via the backup API now,
    # so arbitrary bytes are (correctly) rejected as not-a-database.
    legacy_db = data / "circleflix.db"
    conn = sqlite3.connect(legacy_db)
    try:
        conn.execute("CREATE TABLE legacy_marker (value TEXT)")
        conn.execute("INSERT INTO legacy_marker VALUES ('kept')")
        conn.commit()
    finally:
        conn.close()
    thumb_cache = data / "thumb-cache"
    thumb_cache.mkdir()
    (thumb_cache / "thumb-1.jpg").write_bytes(b"thumb-bytes")
    (posters / "ep-1.jpg").write_bytes(b"poster-bytes")
    (data / "download-limits.json").write_text('{"queue_paused": true}')
    monkeypatch.setattr("app.config.PROJECT_ROOT", legacy_root)
    monkeypatch.delenv("CIRCLEFLIX_DB_PATH", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_DATABASE_PATH", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_DB", raising=False)
    return legacy_root, data, posters


def _marker_values(db_path):
    conn = sqlite3.connect(db_path)
    try:
        return conn.execute("SELECT value FROM legacy_marker").fetchall()
    finally:
        conn.close()


def test_migration_copies_db_posters_limits_and_keeps_originals(tmp_path, monkeypatch):
    _root, _data, _posters = _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()

    assert migrate_legacy_state(settings) is True

    assert _marker_values(settings.db_path) == [("kept",)]
    assert (settings.posters_dir / "ep-1.jpg").read_bytes() == b"poster-bytes"
    assert (settings.thumb_cache_dir / "thumb-1.jpg").read_bytes() == b"thumb-bytes"
    assert settings.download_limits_path.read_text() == '{"queue_paused": true}'
    # Originals untouched (copy, never move).
    assert _marker_values(_data / "circleflix.db") == [("kept",)]
    assert (_posters / "ep-1.jpg").read_bytes() == b"poster-bytes"


def test_migration_noop_when_state_db_exists(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    settings.db_path.parent.mkdir(parents=True, exist_ok=True)
    settings.db_path.write_bytes(b"current-db")
    before = settings.db_path.read_bytes()

    assert migrate_legacy_state(settings) is False
    assert settings.db_path.read_bytes() == before
    assert not settings.posters_dir.exists()


def test_migration_skips_explicit_db_path_env(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    custom = tmp_path / "custom.db"
    monkeypatch.setenv("CIRCLEFLIX_DB_PATH", str(custom))

    settings = Settings()
    assert settings.db_path == custom
    assert migrate_legacy_state(settings) is False
    assert not custom.exists()


def test_migration_skips_memory_and_custom_init_db_path(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)

    memory = Settings(db_path=":memory:")
    assert migrate_legacy_state(memory) is False

    custom = Settings(db_path=tmp_path / "other.db")
    assert migrate_legacy_state(custom) is False
    assert not custom.db_path.exists()


def test_migration_no_legacy_db_is_noop(tmp_path, monkeypatch):
    legacy_root = tmp_path / "legacy"
    (legacy_root / "data").mkdir(parents=True)
    monkeypatch.setattr("app.config.PROJECT_ROOT", legacy_root)
    monkeypatch.delenv("CIRCLEFLIX_DB_PATH", raising=False)

    settings = Settings()
    assert migrate_legacy_state(settings) is False
    assert not settings.db_path.exists()


def test_init_db_runs_migration_before_creating_tables(tmp_path, monkeypatch):
    from sqlalchemy import inspect

    from app.db import init_db, reset_engine

    legacy_root, _data, _posters = _legacy_layout(tmp_path, monkeypatch)
    # Replace placeholder bytes with a valid (empty) legacy sqlite file.
    legacy_db = legacy_root / "data" / "circleflix.db"
    legacy_db.unlink()
    sqlite3.connect(legacy_db).close()

    settings = Settings()
    try:
        engine = init_db(settings)
        assert settings.db_path.exists()
        assert "titles" in inspect(engine).get_table_names()
        assert legacy_db.exists()
    finally:
        reset_engine()


# ------------------------------------------------------------------ sqlite URL


@pytest.mark.parametrize(
    ("given", "expected"),
    [
        (":memory:", "sqlite:///:memory:"),
        ("/home/tester/x.db", "sqlite:////home/tester/x.db"),
        ("data/x.db", "sqlite:///data/x.db"),
        ("./x.db", "sqlite:///./x.db"),
        (r"C:\Users\tester\x.db", "sqlite:///C:/Users/tester/x.db"),
        ("C:/Users/tester/x.db", "sqlite:///C:/Users/tester/x.db"),
        (r"\\server\share\x.db", "sqlite:////server/share/x.db"),
        (r"data\x.db", "sqlite:///data/x.db"),
    ],
)
def test_sqlite_database_url_cases(given, expected):
    assert sqlite_database_url(given) == expected


def test_settings_database_url_property_delegates():
    assert Settings(db_path=":memory:").database_url == "sqlite:///:memory:"
    assert Settings(db_path="/tmp/somewhere/x.db").database_url == (
        "sqlite:////tmp/somewhere/x.db"
    )


# ------------------------------------------------------------------ frozen seams


def test_frozen_portable_base_is_exe_dir_and_marker_enables_portable(
    tmp_path, monkeypatch
):
    exe_dir = tmp_path / "usb"
    exe_dir.mkdir()
    exe = exe_dir / "CircleFlix.exe"
    exe.write_bytes(b"")
    (exe_dir / "portable.txt").write_text("", encoding="utf-8")
    monkeypatch.setattr(sys, "frozen", True, raising=False)
    monkeypatch.setattr(sys, "executable", str(exe))

    assert _portable_base_dir() == exe_dir.resolve()
    assert resolve_config_dir({}) == exe_dir.resolve() / "data"
    assert resolve_state_dir({}) == exe_dir.resolve() / "data" / "state"


def test_frozen_skips_project_env_fallback(tmp_path, monkeypatch):
    project_env = PROJECT_ROOT / ".env"
    if project_env.exists():
        pytest.skip("dev checkout .env present; refusing to clobber it")
    config_dir = tmp_path / "cfg"
    config_dir.mkdir()
    (config_dir / ".env").write_text("CIRCLEFLIX_PLAYER=vlc\n", encoding="utf-8")
    monkeypatch.setenv("CIRCLEFLIX_CONFIG_DIR", str(config_dir))
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    fake_exe_dir = tmp_path / "fakebin"
    fake_exe_dir.mkdir()
    monkeypatch.setattr(sys, "frozen", True, raising=False)
    monkeypatch.setattr(sys, "executable", str(fake_exe_dir / "CircleFlix.exe"))
    try:
        project_env.write_text("CIRCLEFLIX_PORT=21021\n", encoding="utf-8")

        frozen = Settings()
        assert frozen.port == 18765  # project .env never read when frozen
        assert frozen.player == "vlc"  # config-dir .env still read

        monkeypatch.setattr(sys, "frozen", False)
        assert Settings().port == 21021  # dev fallback resumes unfrozen
    finally:
        project_env.unlink(missing_ok=True)


# ------------------------------------------------------------------ migration failure modes


def test_migration_backup_failure_leaves_no_dest_and_retry_succeeds(
    tmp_path, monkeypatch
):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    real_connect = sqlite3.connect
    calls = {"dst": 0}

    class FailingDst:
        """Wraps the dest connection so the backup call fails mid-copy."""

        def __init__(self, conn):
            self._conn = conn

        def backup(self, *args, **kwargs):
            raise sqlite3.OperationalError("simulated backup failure")

        def __getattr__(self, name):
            return getattr(self._conn, name)

    def flaky_connect(target, *args, **kwargs):
        conn = real_connect(target, *args, **kwargs)
        if "mode=ro" in str(target):
            return conn  # read-only source connection: leave real
        calls["dst"] += 1
        return FailingDst(conn) if calls["dst"] == 1 else conn

    monkeypatch.setattr(sqlite3, "connect", flaky_connect)

    assert migrate_legacy_state(settings) is False
    assert not settings.db_path.exists()
    leftovers = [
        p.name
        for p in settings.state_dir.iterdir()
        if ".tmp-" in p.name or p.name == ".migration-claim"
    ]
    assert leftovers == []
    # Independent pieces still migrated despite the DB piece failing.
    assert (settings.posters_dir / "ep-1.jpg").exists()

    assert migrate_legacy_state(settings) is True
    assert _marker_values(settings.db_path) == [("kept",)]


def test_migration_snapshots_uncheckpointed_wal_rows(tmp_path, monkeypatch):
    legacy_root = tmp_path / "legacy"
    data = legacy_root / "data"
    data.mkdir(parents=True)
    legacy_db = data / "circleflix.db"
    conn = sqlite3.connect(legacy_db)
    try:
        conn.execute("PRAGMA journal_mode=WAL")
        conn.execute("CREATE TABLE legacy_marker (value TEXT)")
        conn.execute("INSERT INTO legacy_marker VALUES ('wal-kept')")
        conn.commit()
        wal = Path(f"{legacy_db}-wal")
        assert wal.is_file()  # writer still open: rows live only in the WAL

        monkeypatch.setattr("app.config.PROJECT_ROOT", legacy_root)
        monkeypatch.delenv("CIRCLEFLIX_DB_PATH", raising=False)
        settings = Settings()

        assert migrate_legacy_state(settings) is True
        assert _marker_values(settings.db_path) == [("wal-kept",)]
    finally:
        conn.close()


def _write_claim(state_dir, *, pid, token, age_seconds=0.0):
    claim = state_dir / ".migration-claim"
    claim.mkdir(parents=True, exist_ok=True)
    owner = claim / "owner"
    owner.write_text(f"pid={pid} token={token}\n", encoding="utf-8")
    if age_seconds:
        old = time.time() - age_seconds
        os.utime(claim, (old, old))
    return claim, owner


def test_live_claim_holder_raises_without_overwriting(tmp_path, monkeypatch):
    # Updated semantics: a live holder past the wait is a fail-fast
    # RuntimeError, never a silent skip that lets startup diverge.
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    claim, owner = _write_claim(
        settings.state_dir, pid=os.getpid(), token="holder-token"
    )

    with pytest.raises(RuntimeError, match="migrating state"):
        migrate_legacy_state(settings, claim_wait_seconds=0.3)

    assert not settings.db_path.exists()
    assert claim.is_dir()  # not ours: left in place for its real holder
    assert "token=holder-token" in owner.read_text(encoding="utf-8")


def test_migration_waits_for_claim_release_then_proceeds(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    settings.state_dir.mkdir(parents=True, exist_ok=True)
    claim = settings.state_dir / ".migration-claim"
    claim.mkdir()

    def release_later():
        time.sleep(0.3)
        # Retry well past the waiter's 10s claim wait: on Windows the
        # waiter's repeated stat/read handles can transiently block
        # directory removal, and a single rmtree race must not strand
        # the waiter until expiry. Unlink the owner file first, then
        # rmdir, retrying either until the claim dir is gone.
        deadline = time.monotonic() + 15
        while claim.exists() and time.monotonic() < deadline:
            try:
                (claim / "owner").unlink(missing_ok=True)
            except OSError:
                pass
            try:
                claim.rmdir()
            except OSError:
                time.sleep(0.05)

    releaser = threading.Thread(target=release_later)
    releaser.start()
    try:
        assert migrate_legacy_state(settings, claim_wait_seconds=10) is True
        assert _marker_values(settings.db_path) == [("kept",)]
    finally:
        releaser.join(timeout=5)


def test_stale_claim_is_broken_and_migration_proceeds(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    settings.state_dir.mkdir(parents=True, exist_ok=True)
    claim = settings.state_dir / ".migration-claim"
    claim.mkdir()
    old = time.time() - 200
    claim.touch()
    os.utime(claim, (old, old))

    assert migrate_legacy_state(settings) is True
    assert _marker_values(settings.db_path) == [("kept",)]
    assert not claim.exists()


def test_successor_claim_survives_predecessor_release(tmp_path):
    state_dir = tmp_path / "state"
    state_dir.mkdir()
    claim, token_a = _acquire_migration_claim(state_dir, wait_seconds=1.0)
    owner = claim / "owner"
    assert f"token={token_a}" in owner.read_text(encoding="utf-8")

    # Successor breaks the presumed-stale claim and installs its own.
    shutil.rmtree(claim)
    claim.mkdir()
    owner.write_text(f"pid={os.getpid()} token=successor-token\n", encoding="utf-8")

    _release_migration_claim(claim, token_a)
    assert claim.is_dir()
    assert "token=successor-token" in owner.read_text(encoding="utf-8")

    _release_migration_claim(claim, "successor-token")
    assert not claim.exists()


def test_stale_claim_with_live_pid_is_not_broken(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    claim, owner = _write_claim(
        settings.state_dir,
        pid=os.getpid(),
        token="live-holder",
        age_seconds=200,
    )

    with pytest.raises(RuntimeError, match="migrating state"):
        migrate_legacy_state(settings, claim_wait_seconds=0.3)

    assert not settings.db_path.exists()
    assert claim.is_dir()
    assert "token=live-holder" in owner.read_text(encoding="utf-8")


def test_claim_expiry_with_unremovable_claim_raises_bounded(tmp_path, monkeypatch):
    # Regression: expiry/stale break attempts must be terminal. With
    # rmtree persistently failing (Windows handle contention), the
    # acquire loop previously cycled forever past the deadline.
    import subprocess

    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    child = subprocess.Popen([sys.executable, "-c", "pass"])
    child.wait(timeout=10)
    assert not _pid_alive(child.pid)
    claim, _owner = _write_claim(settings.state_dir, pid=child.pid, token="dead-holder")
    real_rmtree = shutil.rmtree
    monkeypatch.setattr("app.config.shutil.rmtree", lambda *a, **k: None)

    started = time.monotonic()
    try:
        with pytest.raises(RuntimeError, match="migrating state"):
            migrate_legacy_state(settings, claim_wait_seconds=0.3)
    finally:
        real_rmtree(claim, ignore_errors=True)

    assert time.monotonic() - started < 5
    assert not settings.db_path.exists()


def test_stale_claim_with_dead_pid_is_broken(tmp_path, monkeypatch):
    import subprocess

    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    child = subprocess.Popen([sys.executable, "-c", "pass"])
    child.wait(timeout=10)
    assert not _pid_alive(child.pid)

    _write_claim(
        settings.state_dir, pid=child.pid, token="dead-holder", age_seconds=200
    )

    assert migrate_legacy_state(settings) is True
    assert _marker_values(settings.db_path) == [("kept",)]
    assert not (settings.state_dir / ".migration-claim").exists()


def test_pid_alive_current_pid_true_and_returns():
    # On Windows pre-fix this dispatched a real Ctrl-C event to the
    # pytest process itself (os.kill(pid, 0) == CTRL_C_EVENT there).
    assert _pid_alive(os.getpid()) is True


def test_pid_alive_dead_pid_false():
    import subprocess

    child = subprocess.Popen([sys.executable, "-c", "pass"])
    child.wait(timeout=10)
    assert _pid_alive(child.pid) is False


def test_pid_alive_nonpositive_false():
    assert _pid_alive(0) is False
    assert _pid_alive(-1) is False


def test_claim_heartbeat_touches_mtime_between_pieces(tmp_path, monkeypatch):
    import app.config as config_module

    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    real_copy_tree = config_module._copy_tree_atomic
    seen = []

    def spy_copy_tree(src_dir, dest_dir, *, state_dir):
        claim = state_dir / ".migration-claim"
        owner = claim / "owner"
        mtime = claim.stat().st_mtime
        seen.append((owner.is_file(), mtime))
        if len(seen) == 1:
            # Backdate as if the first tree copy took a long time; the
            # heartbeat before the next piece must refresh it.
            old = mtime - 50
            os.utime(claim, (old, old))
        return real_copy_tree(src_dir, dest_dir, state_dir=state_dir)

    monkeypatch.setattr("app.config._copy_tree_atomic", spy_copy_tree)

    assert migrate_legacy_state(settings) is True
    assert len(seen) >= 2  # posters + thumb-cache tree pieces
    assert all(owner_present for owner_present, _mtime in seen)
    assert seen[1][1] > seen[0][1] - 25  # refreshed, not the backdated value


# ------------------------------------------- pre-created empty dest dirs (real flow)


def test_create_app_then_init_db_migrates_into_precreated_posters_dir(
    tmp_path, monkeypatch
):
    # Real startup ordering (app.main lifespan): create_app mkdirs the
    # posters dir empty at construction; init_db/migration runs after.
    # The posters piece must still migrate into that empty dir.
    from app.db import init_db, reset_engine
    from app.main import create_app

    _root, data, posters = _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    app = create_app(settings)
    assert settings.posters_dir.is_dir()
    assert list(settings.posters_dir.iterdir()) == []  # pre-created, empty

    try:
        init_db(settings)

        assert (settings.posters_dir / "ep-1.jpg").read_bytes() == b"poster-bytes"
        assert (settings.thumb_cache_dir / "thumb-1.jpg").read_bytes() == (
            b"thumb-bytes"
        )
        assert settings.download_limits_path.read_text() == ('{"queue_paused": true}')
        assert _marker_values(settings.db_path) == [("kept",)]
        # Originals intact.
        assert (posters / "ep-1.jpg").read_bytes() == b"poster-bytes"
        assert _marker_values(data / "circleflix.db") == [("kept",)]
        assert app is not None
    finally:
        reset_engine()


def test_empty_dest_dir_migrates(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    settings.posters_dir.mkdir(parents=True)

    assert migrate_legacy_state(settings) is True
    assert (settings.posters_dir / "ep-1.jpg").read_bytes() == b"poster-bytes"


def test_nonempty_dest_dir_is_skipped(tmp_path, monkeypatch):
    _legacy_layout(tmp_path, monkeypatch)
    settings = Settings()
    settings.posters_dir.mkdir(parents=True)
    sentinel = settings.posters_dir / "user-file.jpg"
    sentinel.write_bytes(b"user-data")

    assert migrate_legacy_state(settings) is True  # DB piece unaffected

    assert sentinel.read_bytes() == b"user-data"
    assert not (settings.posters_dir / "ep-1.jpg").exists()
