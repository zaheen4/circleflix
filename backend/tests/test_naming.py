from app.scraper.naming import (
    is_video_file,
    parse_episode_tag,
    parse_quality,
    parse_season_number,
    parse_show_folder,
)


def test_parse_episode_tag():
    assert parse_episode_tag("mr.robot.s01e01.1080p.bluray.x264-rovers.mkv") == (1, 1)
    assert parse_episode_tag("Show.S02E12.720p.mkv") == (2, 12)
    assert parse_episode_tag("some.movie.2020.1080p.mkv") is None


def test_parse_episode_tag_variants():
    assert parse_episode_tag("Show.1x02.mkv") == (1, 2)
    assert parse_episode_tag("Show.2X12.720p.mkv") == (2, 12)
    # ftp16 post titles look like "Mr Robot.S1.E1"
    assert parse_episode_tag("Mr Robot.S1.E1") == (1, 1)
    assert parse_episode_tag("Mr.Robot.S01E01.eps1.0_x.mkv.1080p.mkv") == (1, 1)
    # A season folder alone has no episode number.
    assert parse_episode_tag("Mr.Robot.S01.1080p.BluRay.x264-ROVERS[rartv]") is None
    # Real S02 double episode: first tag wins.
    assert parse_episode_tag("Mr.Robot.S02E01E02.1080p.BluRay.x264-SHORTBREHD.mkv") == (
        2,
        1,
    )


def test_parse_quality():
    assert parse_quality("mr.robot.s01e01.1080p.bluray.x264-rovers.mkv") == "1080p"
    assert parse_quality("Show.S02E12.720p.WEB-DL.mkv") == "720p"
    assert parse_quality("Show.2160p.mkv") == "2160p"
    assert parse_quality("Show.4K.mkv") == "2160p"
    assert parse_quality("some.movie.2020.mkv") is None


def test_parse_show_folder():
    assert parse_show_folder("Mr. Robot (TV Series 2015-2019)") == ("Mr. Robot", 2015)
    assert parse_show_folder(
        "Mr. Robot (TV Series 2015-2019) [Dual Audio] [Hin+Eng]"
    ) == (
        "Mr. Robot",
        2015,
    )
    assert parse_show_folder("24 (TV Series 2001–2010)") == ("24", 2001)
    assert parse_show_folder("11.22.63 (TV Mini-Series 2016)") == ("11.22.63", 2016)
    assert parse_show_folder("(Un)Well (TV Series 2020-)") == ("(Un)Well", 2020)
    assert parse_show_folder("Show.Name.No.Year") == ("Show.Name.No.Year", None)


def test_parse_season_number():
    assert parse_season_number("Mr.Robot.S01.1080p.BluRay.x264-ROVERS[rartv]") == 1
    assert parse_season_number("Season 1 1080p") == 1
    assert parse_season_number("Season 12") == 12
    # Show folders mention a year range, not a season number.
    assert parse_season_number("Mr. Robot (TV Series 2015-2019)") is None
    assert parse_season_number("24 (TV Series 2001–2010)") is None


def test_is_video_file():
    assert is_video_file("episode.mkv")
    assert is_video_file("episode.MP4")
    assert is_video_file("Mr.Robot.S01E01.eps1.0_x.mov.1080p.mkv")
    assert not is_video_file("readme.txt")
    assert not is_video_file("episode")
    assert not is_video_file("archive.rar")
