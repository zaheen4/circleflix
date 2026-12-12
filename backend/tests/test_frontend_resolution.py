"""Frontend dist resolution: dev frontend/dist wins, packaged app/_static
is the fallback, and neither existing resolves to None."""

from app.main import _resolve_frontend_dist


def _point(monkeypatch, tmp_path, *, dev: bool, packaged: bool):
    dev_dir = tmp_path / "frontend-dist"
    packaged_dir = tmp_path / "_static"
    if dev:
        dev_dir.mkdir()
    if packaged:
        packaged_dir.mkdir()
    monkeypatch.setattr("app.main.FRONTEND_DIST", dev_dir)
    monkeypatch.setattr("app.main._PACKAGED_STATIC", packaged_dir)
    return dev_dir, packaged_dir


def test_dev_dist_wins_over_packaged_static(tmp_path, monkeypatch):
    dev_dir, _packaged_dir = _point(
        monkeypatch, tmp_path, dev=True, packaged=True
    )
    assert _resolve_frontend_dist() == dev_dir


def test_packaged_static_used_when_no_dev_dist(tmp_path, monkeypatch):
    _dev_dir, packaged_dir = _point(
        monkeypatch, tmp_path, dev=False, packaged=True
    )
    assert _resolve_frontend_dist() == packaged_dir


def test_no_dist_anywhere_resolves_none(tmp_path, monkeypatch):
    _point(monkeypatch, tmp_path, dev=False, packaged=False)
    assert _resolve_frontend_dist() is None
