"""CircleFTP directory-listing scraper and URL resolver."""

from app.scraper.listing import DirEntry, parse_listing, parse_size
from app.scraper.naming import (
    is_video_file,
    parse_episode_tag,
    parse_quality,
    parse_season_folders,
    parse_season_number,
    parse_show_folder,
)
from app.scraper.resolver import (
    INDEX_ROOTS,
    IndexRoot,
    SourceFolder,
    UnresolvableSourceError,
    fetch_index_roots,
    resolve_source_url,
)

__all__ = [
    "INDEX_ROOTS",
    "DirEntry",
    "IndexRoot",
    "SourceFolder",
    "UnresolvableSourceError",
    "fetch_index_roots",
    "is_video_file",
    "parse_episode_tag",
    "parse_listing",
    "parse_quality",
    "parse_season_folders",
    "parse_season_number",
    "parse_show_folder",
    "parse_size",
    "resolve_source_url",
]
