"""Pure helpers for CircleFTP file/folder naming conventions.

Examples seen in the wild (ftp6/ftp16 fixtures):

* ``mr.robot.s01e01.1080p.bluray.x264-rovers.mkv``
* ``Mr.Robot.S01.1080p.BluRay.x264-ROVERS[rartv]`` (season folder)
* ``Mr. Robot (TV Series 2015-2019)`` (show folder)
* ``Season 1 1080p`` (ftp16 season folder)
"""

import re
from pathlib import PurePosixPath
from urllib.parse import unquote

from app.scraper.listing import DirEntry

VIDEO_EXTENSIONS = {
    ".mkv",
    ".mp4",
    ".avi",
    ".mov",
    ".wmv",
    ".flv",
    ".webm",
    ".m4v",
    ".mpg",
    ".mpeg",
    ".ts",
    ".m2ts",
    ".3gp",
}

_EPISODE_SXXEXX_RE = re.compile(
    r"(?<![a-z0-9])s[.\-_ ]?(\d{1,2})[.\-_ ]*e[.\-_ ]?(\d{1,3})(?!\d)",
    re.IGNORECASE,
)
_EPISODE_NXN_RE = re.compile(
    r"(?<![0-9a-z])(\d{1,2})x(\d{1,3})(?![0-9a-z])", re.IGNORECASE
)
_RESOLUTION_RE = re.compile(r"\b(2160|1440|1080|720|576|540|480)p\b", re.IGNORECASE)
_DIMENSIONS_RE = re.compile(r"\b(\d{3,4})x(\d{3,4})\b")
_4K_RE = re.compile(r"\b4k\b|\buhd\b", re.IGNORECASE)
_YEAR_PAREN_RE = re.compile(r"\(\s*[^()]*?\b((?:19|20)\d{2})\b[^()]*\)")
_SEASON_WORD_RE = re.compile(r"\bseason\s*(\d{1,3})\b", re.IGNORECASE)
_SEASON_SXX_RE = re.compile(r"(?<![a-z0-9])s(\d{1,2})(?![a-z0-9])", re.IGNORECASE)


def is_video_file(name: str) -> bool:
    """True when ``name`` ends in a known video extension (final suffix)."""
    return PurePosixPath(name.rstrip("/")).suffix.lower() in VIDEO_EXTENSIONS


def parse_episode_tag(filename: str) -> tuple[int, int] | None:
    """Return ``(season, episode)`` for ``S01E02``/``1x02`` style tags."""
    # Work on the basename so directory-like names cannot leak digits in.
    basename = unquote(filename).rstrip("/").rsplit("/", 1)[-1]
    match = _EPISODE_SXXEXX_RE.search(basename)
    if match:
        return int(match.group(1)), int(match.group(2))
    match = _EPISODE_NXN_RE.search(basename)
    if match:
        return int(match.group(1)), int(match.group(2))
    return None


def parse_quality(filename: str) -> str | None:
    """Return the resolution token ("1080p", "720p", ...) in ``filename``.

    ``4K``/``UHD`` normalise to ``2160p``; a ``1920x1080`` style size maps
    to its vertical resolution. Returns ``None`` when no resolution is named
    (e.g. a bare ``WEB-DL`` file) rather than inventing one.
    """
    basename = unquote(filename).rstrip("/").rsplit("/", 1)[-1]
    match = _RESOLUTION_RE.search(basename)
    if match:
        return f"{match.group(1)}p"
    dimensions = _DIMENSIONS_RE.search(basename)
    if dimensions:
        width, height = int(dimensions.group(1)), int(dimensions.group(2))
        return f"{min(width, height)}p"
    if _4K_RE.search(basename):
        return "2160p"
    return None


def parse_show_folder(name: str) -> tuple[str, int | None]:
    """Split a show folder name into (title, first_year).

    ``"Mr. Robot (TV Series 2015-2019)" -> ("Mr. Robot", 2015)``. Trailing
    bracket groups such as ``[Dual Audio]`` after the year parenthetical are
    dropped; names without a parenthesised year return ``(name, None)``.
    """
    cleaned = unquote(name).strip().rstrip("/")
    match = _YEAR_PAREN_RE.search(cleaned)
    if not match:
        return cleaned, None
    year = int(match.group(1))
    if match.start() > 0:
        title = cleaned[: match.start()]
    else:
        title = cleaned[match.end() :]
    title = re.sub(r"\s*\[.*\]\s*$", "", title.strip()).strip(" -–—")
    return (title or cleaned), year


def parse_season_number(name: str) -> int | None:
    """Season number encoded in a season folder name, if any.

    Handles ``Season 1 1080p`` and ``Mr.Robot.S01.1080p...``. Show folders
    such as ``Mr. Robot (TV Series 2015-2019)`` deliberately do not match:
    they carry a year range, not a season number.
    """
    cleaned = unquote(name).rstrip("/")
    match = _SEASON_WORD_RE.search(cleaned)
    if match:
        return int(match.group(1))
    match = _SEASON_SXX_RE.search(cleaned)
    if match:
        return int(match.group(1))
    return None


def parse_season_folders(entries: list[DirEntry]) -> list[tuple[int, DirEntry]]:
    """Directory entries that look like season folders, sorted by season.

    Returns ``[(season_number, entry), ...]`` for ALL season-folder
    entries, de-duplicated by exact URL only (I-5): alternate-quality
    folders for the same season (``Season 1 720p`` + ``Season 1 1080p``)
    all survive, in listing order within a season, so the resolver
    fetches every one and downstream quality filtering/dedupe can choose.
    This is the helper Task 4 can use on ``SourceFolder.entries`` of a
    series-root folder, and the resolver uses it to decide when to recurse.
    """
    seasons: list[tuple[int, DirEntry]] = []
    seen_urls: set[str] = set()
    for entry in entries:
        if not entry.is_dir or entry.url in seen_urls:
            continue
        seen_urls.add(entry.url)
        number = parse_season_number(entry.name)
        if number is not None:
            seasons.append((number, entry))
    # Stable sort: listing order is preserved within the same season.
    return sorted(seasons, key=lambda item: item[0])
