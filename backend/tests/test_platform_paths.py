"""Platform config/state dirs, settings layering (init > env > .env >
settings.json > defaults), legacy migration, and sqlite URL building."""

import json
import sqlite3
from pathlib import Path

import pytest

from app.config import (
    PROJECT_ROOT,
    Settings,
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
    assert str(config_dir).endswith(r"AppData\Roaming/CircleFlix")
    assert str(state_dir).endswith(r"AppData\Local/CircleFlix")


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
    assert resolve_config_dir(env, home=HOME, platform_name="linux", portable_base=base) == (
        Path("/custom/config")
    )
    assert resolve_state_dir(env, home=HOME, platform_name="linux", portable_base=base) == (
        Path("/custom/state")
    )


def test_portable_mode_via_env_and_marker(tmp_path):
    base = tmp_path / "usb"
    base.mkdir()

    env_on = {"CIRCLEFLIX_PORTABLE": "1"}
    assert resolve_config_dir(env_on, portable_base=base) == base / "data"
    assert resolve_state_dir(env_on, portable_base=base) == base / "data" / "state"

    env_off = {"CIRCLEFLIX_PORTABLE": "0"}
    assert resolve_config_dir(env_off, home=HOME, platform_name="linux", portable_base=base) == (
        Path(HOME) / ".config" / "circleflix"
    )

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
    settings = Settings(
        config_dir=tmp_path / "cfg2", state_dir=tmp_path / "state2"
    )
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
        json.dumps({"player_path": "/opt/from-name", "CIRCLEFLIX_PLAYER_PATH": "/opt/from-alias"}),
        encoding="utf-8",
    )
    assert Settings().player_path == "/opt/from-alias"

    (config_dir / "settings.json").write_text(
        json.dumps({"player_path": "  /opt/from-name  "}), encoding="utf-8"
    )
    assert Settings().player_path == "/opt/from-name"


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
