"""Show/movie metadata clients: TVmaze primary, TMDB optional."""

from app.metadata.matcher import (
    EpisodeMeta,
    MetadataCandidate,
    MetadataUnavailable,
    apply_metadata,
    download_episode_thumb,
    ensure_tmdb_backdrop,
    find_candidates,
)
from app.metadata.tmdb import tmdb_image_url, tmdb_search
from app.metadata.tvmaze import tvmaze_episodes, tvmaze_search, tvmaze_show

__all__ = [
    "EpisodeMeta",
    "MetadataCandidate",
    "MetadataUnavailable",
    "apply_metadata",
    "download_episode_thumb",
    "find_candidates",
    "tmdb_image_url",
    "tmdb_search",
    "tvmaze_episodes",
    "tvmaze_search",
    "tvmaze_show",
]
