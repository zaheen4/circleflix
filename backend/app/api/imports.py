"""Import existing local video files into the library.

``POST /api/import/scan`` walks a home-relative folder (default
``~/Downloads/Videos``, max depth 3, hidden dirs skipped) and suggests
library episodes matching each file by parsed SxxExx tag + title-token
overlap. ``POST /api/import/commit`` moves files into the Jellyfin
library layout and records a complete DownloadJob per file.

Path guards are load-bearing: scan/commit sources must resolve inside
the user's home directory, and destinations inside ``library_path``.
"""

import logging
import os
import re
import shutil
from pathlib import Path
from urllib.parse import unquote, urlsplit

from fastapi import APIRouter, Depends, HTTPException, Request
from sqlalchemy.orm import Session

from app.db import get_session
from app.downloads.worker import dest_path_for, sanitize_component
from app.models import (
    DownloadJob,
    DownloadJobStatus,
    Episode,
    EpisodeStatus,
    Season,
    Title,
    TitleKind,
)
from app.scraper.naming import is_video_file, parse_episode_tag
from app.schemas import (
    ImportCommitItem,
    ImportCommitOut,
    ImportCommitRequest,
    ImportCommitResultOut,
    ImportScanItemOut,
    ImportScanOut,
    ImportScanRequest,
    ImportSuggestionOut,
    ParsedEpisodeOut,
)

router = APIRouter(prefix="/api/import", tags=["import"])

logger = logging.getLogger(__name__)

DEFAULT_SCAN_PATH = "~/Downloads/Videos"
MAX_DEPTH = 3

_TOKEN_RE = re.compile(r"[a-z0-9]+")


def _home() -> Path:
    """Home directory (patchable in tests)."""
    return Path.home()


def tokens_of(text: str) -> set[str]:
    """Lowercase alphanumeric tokens of ``text`` (non-alnum stripped)."""
    return set(_TOKEN_RE.findall((text or "").lower()))


def _within(path: Path, root: Path) -> bool:
    return path.is_relative_to(root)


def _path_from_user(value: str, home: Path) -> Path:
    """Resolve ``~``/relative user paths against the (patchable) home."""
    if value == "~" or value.startswith("~/"):
        candidate = home / value[1:].lstrip("/")
    else:
        candidate = Path(value).expanduser()
    if not candidate.is_absolute():
        candidate = home / candidate
    return candidate


def _resolve_scan_root(raw: str | None) -> Path:
    home = _home().resolve()
    value = (raw or "").strip() or DEFAULT_SCAN_PATH
    resolved = _path_from_user(value, home).resolve()
    if not _within(resolved, home):
        raise HTTPException(
            status_code=400,
            detail=f"Path must be within your home directory: {value}",
        )
    return resolved


def _walk_video_files(root: Path) -> list[Path]:
    """Bounded traversal: prune hidden/too-deep dirs, never follow links.

    ``os.walk(followlinks=False)`` never descends into symlinked dirs;
    hidden dirs and dirs beyond ``MAX_DEPTH`` are pruned in-place during
    traversal (nothing deeper is ever visited). A candidate file whose
    resolved path escapes the resolved root (e.g. a symlink to a file
    outside the scan root) is excluded.
    """
    root_resolved = root.resolve()
    files: list[Path] = []
    for dirpath, dirnames, filenames in os.walk(root, followlinks=False):
        current = Path(dirpath)
        try:
            rel = current.relative_to(root)
        except ValueError:
            dirnames[:] = []
            continue
        depth = 0 if str(rel) == "." else len(rel.parts)
        dirnames[:] = sorted(
            dirname
            for dirname in dirnames
            if not dirname.startswith(".") and depth + 1 <= MAX_DEPTH
        )
        if depth > MAX_DEPTH:
            continue
        for name in sorted(filenames):
            if not is_video_file(name):
                continue
            path = current / name
            try:
                resolved = path.resolve()
            except OSError:
                continue
            if not resolved.is_relative_to(root_resolved):
                continue
            files.append(path)
    files.sort(key=str)
    return files


def _file_url_filename(episode: Episode) -> str:
    if episode.filename:
        return episode.filename
    if episode.file_url:
        return unquote(urlsplit(episode.file_url).path).rstrip("/").rsplit("/", 1)[-1]
    return ""


def _movie_suggestions(session: Session, path: Path) -> list[ImportSuggestionOut]:
    """Suggestions for files with no SxxExx tag: library MOVIE titles scored
    by title-token containment in the filename/parent tokens
    (``|intersection| / |title tokens|``, +0.1 when the title's year token
    appears in the file tokens). Top 3 with score >= 0.5; the stored int
    ``score`` is the capped fraction as a percentage (0-100)."""
    file_tokens = tokens_of(f"{path.name} {path.parent.name}")
    movies = session.query(Title).filter_by(kind=TitleKind.MOVIE).all()
    scored: list[tuple[float, str, int, ImportSuggestionOut]] = []
    for title in movies:
        title_tokens = tokens_of(title.name)
        if not title_tokens:
            continue
        fraction = len(title_tokens & file_tokens) / len(title_tokens)
        if title.year is not None and str(title.year) in file_tokens:
            fraction += 0.1
        if fraction < 0.5:
            continue
        episode = (
            session.query(Episode)
            .filter_by(title_id=title.id)
            .order_by(Episode.id)
            .first()
        )
        if episode is None:
            continue
        scored.append(
            (
                -fraction,
                title.name.lower(),
                episode.id or 0,
                ImportSuggestionOut(
                    episode_id=episode.id,
                    title_id=title.id,
                    title_name=title.name,
                    # Movies carry no episode code in suggestion labels.
                    season_number=None,
                    number=None,
                    file_url_filename=_file_url_filename(episode),
                    score=int(round(min(fraction, 1.0) * 100)),
                ),
            )
        )
    scored.sort(key=lambda item: item[:3])
    return [item[3] for item in scored[:3]]


def _suggestions(
    session: Session, path: Path, parsed: tuple[int, int] | None
) -> list[ImportSuggestionOut]:
    if parsed is None:
        return _movie_suggestions(session, path)
    season, episode_number = parsed
    episodes = (
        session.query(Episode)
        .filter_by(season_number=season, number=episode_number)
        .all()
    )
    file_tokens = tokens_of(f"{path.name} {path.parent.name}")
    scored: list[tuple[int, str, int, ImportSuggestionOut]] = []
    for episode in episodes:
        title = session.get(Title, episode.title_id)
        if title is None:
            continue
        title_tokens = tokens_of(title.name)
        score = len(title_tokens & file_tokens)
        if score <= 0:
            continue
        scored.append(
            (
                -score,
                title.name.lower(),
                episode.id or 0,
                ImportSuggestionOut(
                    episode_id=episode.id,
                    title_id=title.id,
                    title_name=title.name,
                    season_number=episode.season_number,
                    number=episode.number,
                    file_url_filename=_file_url_filename(episode),
                    score=score,
                ),
            )
        )
    scored.sort(key=lambda item: item[:3])
    return [item[3] for item in scored[:3]]


def _library_path(request: Request) -> Path:
    settings = getattr(request.app.state, "settings", None)
    if settings is not None and getattr(settings, "library_path", None) is not None:
        return Path(settings.library_path)
    from app.config import Settings

    return Path(Settings().library_path)


@router.post("/scan", response_model=ImportScanOut)
def scan_import(
    payload: ImportScanRequest, session: Session = Depends(get_session)
) -> ImportScanOut:
    """Scan a home-relative folder for importable video files."""
    root = _resolve_scan_root(payload.path)
    if not root.is_dir():
        raise HTTPException(
            status_code=400, detail=f"Folder not found: {root}"
        )
    items: list[ImportScanItemOut] = []
    for path in _walk_video_files(root):
        tag = parse_episode_tag(path.name)
        try:
            size = path.stat().st_size
        except OSError:
            continue
        items.append(
            ImportScanItemOut(
                path=str(path),
                size_bytes=size,
                parsed_episode=(
                    ParsedEpisodeOut(season=tag[0], episode=tag[1])
                    if tag is not None
                    else None
                ),
                parent_name=path.parent.name,
                suggestions=_suggestions(session, path, tag),
            )
        )
    return ImportScanOut(path=str(root), items=items)


def _movie_dest(library_path: Path, name: str, year: int | None, filename: str) -> Path:
    title_dir = sanitize_component(name)
    if year is not None:
        title_dir = f"{title_dir} ({year})"
    return library_path / "Movies" / title_dir / sanitize_component(filename)


def _commit_one(
    session: Session, library_path: Path, item: ImportCommitItem
) -> ImportCommitResultOut:
    home = _home().resolve()
    library_root = library_path.resolve()
    src_raw = item.src_path
    src = _path_from_user(src_raw, home).resolve()
    if not _within(src, home):
        return ImportCommitResultOut(
            src_path=src_raw,
            ok=False,
            error="Source path is outside your home directory",
        )
    if not src.is_file():
        return ImportCommitResultOut(
            src_path=src_raw, ok=False, error="Source file not found"
        )
    try:
        size = src.stat().st_size
    except OSError as exc:
        return ImportCommitResultOut(src_path=src_raw, ok=False, error=str(exc))

    episode: Episode | None = None
    title: Title | None = None
    if item.episode_id is not None:
        episode = session.get(Episode, item.episode_id)
        if episode is None:
            return ImportCommitResultOut(
                src_path=src_raw, ok=False, error="Episode not found"
            )
        title = session.get(Title, episode.title_id)
        if title is None:
            return ImportCommitResultOut(
                src_path=src_raw, ok=False, error="Title not found for episode"
            )
        dest = dest_path_for(library_path, title, episode)
    else:
        assert item.new_movie is not None
        dest = _movie_dest(
            library_path, item.new_movie.name, item.new_movie.year, src.name
        )

    if not _within(dest.resolve(), library_root):
        return ImportCommitResultOut(
            src_path=src_raw, ok=False, error="Destination is outside the library"
        )
    dest_existed_before = dest.exists()
    if dest_existed_before:
        return ImportCommitResultOut(
            src_path=src_raw,
            ok=False,
            error=f"Destination already exists: {dest}",
        )

    moved = False
    try:
        dest.parent.mkdir(parents=True, exist_ok=True)
        shutil.move(str(src), str(dest))
        moved = True
        if episode is None:
            assert item.new_movie is not None
            title = Title(
                kind=TitleKind.MOVIE,
                name=item.new_movie.name.strip(),
                year=item.new_movie.year,
            )
            session.add(title)
            session.flush()
            session.add(Season(title_id=title.id, number=1))
            episode = Episode(
                title_id=title.id,
                season_number=1,
                number=1,
                name=src.stem,
                filename=src.name,
                file_url=None,
                size_bytes=size,
                status=EpisodeStatus.DOWNLOADED,
            )
            session.add(episode)
            session.flush()
        session.add(
            DownloadJob(
                episode_id=episode.id,
                title_id=episode.title_id,
                url=episode.file_url or "imported-local-file",
                dest_path=str(dest),
                status=DownloadJobStatus.COMPLETE,
                bytes_downloaded=size,
                total_bytes=size,
            )
        )
        episode.status = EpisodeStatus.DOWNLOADED
        session.commit()
    except Exception as exc:  # noqa: BLE001 - per-item error, keep going
        session.rollback()
        if moved and dest.exists() and not src.exists():
            # Move completed but the DB write failed: put the file back.
            try:
                shutil.move(str(dest), str(src))
            except OSError:
                logger.warning("failed to roll back import move for %s", src)
        elif not dest_existed_before and dest.exists():
            # Move itself failed mid-way (``moved`` never set): the dest
            # did not exist before this item, so any partial dest is ours
            # to clean up — otherwise a retry would fail dest-exists.
            try:
                if dest.is_dir() and not dest.is_symlink():
                    dest.rmdir()
                else:
                    dest.unlink()
            except OSError:
                logger.warning(
                    "failed to clean partial import dest %s (src kept at %s)",
                    dest,
                    src,
                    exc_info=True,
                )
        return ImportCommitResultOut(src_path=src_raw, ok=False, error=str(exc))
    return ImportCommitResultOut(src_path=src_raw, ok=True, dest_path=str(dest))


@router.post("/commit", response_model=ImportCommitOut)
def commit_import(
    payload: ImportCommitRequest,
    request: Request,
    session: Session = Depends(get_session),
) -> ImportCommitOut:
    """Move scanned files into the library (one result per item)."""
    library_path = _library_path(request)
    results = [_commit_one(session, library_path, item) for item in payload.items]
    return ImportCommitOut(results=results)
