def test_health_and_defaults(client):
    r = client.get("/api/health")
    assert r.status_code == 200
    assert r.json() == {"status": "ok", "port": 18765}
    from app.config import Settings
    assert Settings().port == 18765
    assert str(Settings().library_path).endswith("Videos/CircleLibrary")


def test_bind_address_resolves_env_file_port(tmp_path, monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    env_file = tmp_path / ".env"
    env_file.write_text("CIRCLEFLIX_PORT=9999\n")
    from app.config import Settings, resolved_bind_address

    settings = Settings(_env_file=str(env_file))
    assert settings.port == 9999
    assert resolved_bind_address(settings) == ("127.0.0.1", 9999)


def test_run_sh_bind_resolver_reads_project_env_file():
    # Exact resolver command run.sh uses (`python -m app.config`); the
    # project .env is the only source (shell CIRCLEFLIX_PORT stripped), so
    # a .env-only port can never diverge from the bound port.
    import os
    import subprocess
    import sys

    from app.config import PROJECT_ROOT

    env_path = PROJECT_ROOT / ".env"
    original = env_path.read_bytes() if env_path.exists() else None
    env = {
        k: v
        for k, v in os.environ.items()
        if k not in {"CIRCLEFLIX_PORT", "CIRCLEFLIX_LAN"}
    }
    env["PYTHONPATH"] = str(PROJECT_ROOT / "backend")
    try:
        env_path.write_text("CIRCLEFLIX_PORT=9999\n")
        result = subprocess.run(
            [sys.executable, "-m", "app.config"],
            cwd=PROJECT_ROOT,
            env=env,
            capture_output=True,
            text=True,
            timeout=30,
        )
        assert result.returncode == 0, result.stderr
        assert result.stdout.strip() == "127.0.0.1 9999"
    finally:
        if original is None:
            env_path.unlink(missing_ok=True)
        else:
            env_path.write_bytes(original)


def test_env_file_lan_resolves_wildcard_host(tmp_path, monkeypatch):
    monkeypatch.delenv("CIRCLEFLIX_PORT", raising=False)
    monkeypatch.delenv("CIRCLEFLIX_LAN", raising=False)
    env_file = tmp_path / ".env"
    env_file.write_text("CIRCLEFLIX_LAN=1\n")
    from app.config import Settings, resolved_bind_address

    settings = Settings(_env_file=str(env_file))
    assert settings.lan is True
    assert resolved_bind_address(settings) == ("0.0.0.0", 18765)


def test_lan_startup_warning_for_env_lan(tmp_path, monkeypatch, caplog):
    import logging

    monkeypatch.setenv("CIRCLEFLIX_LAN", "1")
    from fastapi.testclient import TestClient

    from app.config import Settings
    from app.db import reset_engine
    from app.main import create_app

    settings = Settings(db_path=tmp_path / "lan.db")
    assert settings.lan is True
    app = create_app(settings)
    try:
        with caplog.at_level(logging.WARNING, logger="app.main"):
            with TestClient(app):
                pass
    finally:
        reset_engine()
    assert "LAN" in caplog.text
    assert "0.0.0.0" in caplog.text
