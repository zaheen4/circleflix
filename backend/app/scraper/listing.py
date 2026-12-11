"""Parse HTTP directory listings (Apache mod_autoindex and h5ai fallback).

Both server flavours expose one ``<a href>`` per entry, so a single generic
extraction handles both:

* Apache (e.g. ftp6): rows link to relative names ending in ``.mkv`` for
  files and ``/`` for folders, with size (``5.5G``) and date cells.
* h5ai (e.g. ftp4): the static fallback table links to absolute paths
  (``/FILE/.../Show%20(TV%20Series%202020-)/``) with date cells and empty
  size cells for folders.

Sort links (``?C=N;O=D``), ``_h5ai`` assets, external links, and the
"Parent Directory" row are ignored. Directory-ness is decided from the raw
href path ending in ``/`` before any unquoting of the entry name.
"""

import re
from dataclasses import dataclass
from datetime import datetime
from urllib.parse import unquote, urljoin, urlsplit

# bs4 is imported lazily in parse_listing: directory parsing only happens
# on add-by-URL, and keeping bs4 out of the import graph keeps the idle
# server ~2 MB lighter (measured Task 8).

_SIZE_RE = re.compile(
    r"^\s*(\d+(?:\.\d+)?)\s*([KMGTPE]B?)?\s*$", re.IGNORECASE
)
_SIZE_MULTIPLIERS = {
    "K": 1024,
    "M": 1024**2,
    "G": 1024**3,
    "T": 1024**4,
    "P": 1024**5,
    "E": 1024**6,
}
_DATE_FORMATS = (
    "%Y-%m-%d %H:%M",
    "%Y-%m-%d %H:%M:%S",
    "%d-%b-%Y %H:%M",
    "%Y-%m-%d",
)


@dataclass(frozen=True)
class DirEntry:
    """One row of a directory listing."""

    name: str
    url: str
    size_bytes: int | None = None
    is_dir: bool = False
    modified: datetime | None = None


def parse_size(text: str | None) -> int | None:
    """Parse an Apache/h5ai size cell ("5.5G", "512M", "1.2K", "2048", "-")."""
    if text is None:
        return None
    cleaned = text.replace("\xa0", " ").strip()
    if not cleaned or cleaned == "-":
        return None
    match = _SIZE_RE.match(cleaned)
    if not match:
        return None
    value = float(match.group(1))
    unit = (match.group(2) or "").upper().rstrip("B")
    multiplier = _SIZE_MULTIPLIERS.get(unit, 1) if unit else 1
    return int(round(value * multiplier))


def _parse_modified(text: str) -> datetime | None:
    cleaned = " ".join(text.replace("\xa0", " ").split())
    for fmt in _DATE_FORMATS:
        try:
            return datetime.strptime(cleaned, fmt)
        except ValueError:
            continue
    return None


def _row_metadata(anchor) -> tuple[int | None, datetime | None]:
    """Extract (size_bytes, modified) from the table row holding ``anchor``."""
    row = anchor.find_parent("tr")
    if row is None:
        return None, None
    size_bytes: int | None = None
    modified: datetime | None = None
    for cell in row.find_all(["td", "th"]):
        text = cell.get_text(" ", strip=True)
        if not text or text == "-":
            continue
        if modified is None:
            parsed_date = _parse_modified(text)
            if parsed_date is not None:
                modified = parsed_date
                continue
        if size_bytes is None:
            parsed_size = parse_size(text)
            if parsed_size is not None and _SIZE_RE.match(text):
                size_bytes = parsed_size
    return size_bytes, modified


def parse_listing(html: str | bytes, base_url: str) -> list[DirEntry]:
    """Parse a directory listing page into entries, preserving listing order."""
    if isinstance(html, bytes):
        html = html.decode("utf-8", errors="ignore")
    from bs4 import BeautifulSoup  # lazy: see module comment

    soup = BeautifulSoup(html, "html.parser")
    base_host = (urlsplit(base_url).hostname or "").lower()

    entries: list[DirEntry] = []
    seen_urls: set[str] = set()
    for anchor in soup.find_all("a", href=True):
        href = anchor.get("href", "").strip()
        if not href or href.startswith(("?", "#", "javascript:")):
            continue
        if "_h5ai" in href:
            continue
        text = anchor.get_text(" ", strip=True)
        if text.lower() == "parent directory" or href in {"..", "../", "/"}:
            continue

        url = urljoin(base_url, href)
        split = urlsplit(url)
        if base_host and (split.hostname or "").lower() != base_host:
            continue
        if url in seen_urls:
            continue

        path = split.path
        name = unquote(path.rstrip("/").rsplit("/", 1)[-1])
        if not name or name in {".", ".."}:
            continue

        size_bytes, modified = _row_metadata(anchor)
        seen_urls.add(url)
        entries.append(
            DirEntry(
                name=name,
                url=url,
                size_bytes=size_bytes,
                is_dir=path.endswith("/"),
                modified=modified,
            )
        )
    return entries
