from pathlib import Path

from app.scraper.listing import parse_listing

FIXTURES = Path(__file__).parent / "fixtures"


def test_parse_apache_listing_fixture():
    entries = parse_listing(
        (FIXTURES / "mr_robot_ftp6.html").read_text(encoding="utf-8"),
        "http://ftp6.circleftp.net/FILE/x/",
    )
    files = [e for e in entries if not e.is_dir]
    assert len(files) == 10 and all(e.name.endswith(".mkv") for e in files)
    assert files[0].size_bytes > 3_000_000_000  # S01E01 is 5.5G in the real listing
    assert files[0].name == "mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"
    assert files[0].modified is not None and files[0].modified.year == 2020
    # Parent Directory and ?C= sort links are ignored.
    assert len(entries) == 10
    assert all("Parent Directory" not in e.name for e in entries)


def test_parse_apache_series_root_listing():
    entries = parse_listing(
        (FIXTURES / "mr_robot_series_root.html").read_text(encoding="utf-8"),
        "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/"
        "Mr.%20Robot%20(TV%20Series%202015-2019)/",
    )
    assert len(entries) == 4
    assert all(e.is_dir for e in entries)
    assert [e.name for e in entries] == [
        "Mr.Robot.S01.1080p.BluRay.x264-ROVERS[rartv]",
        "Mr.Robot.S02.1080p.BluRay.x264-SHORTBREHD[rartv]",
        "Mr.Robot.S03.1080p.BluRay.x264-ROVERS[rartv]",
        "Mr.Robot.S04.1080p.BluRay.x264-ROVERS[rartv]",
    ]
    assert all(e.size_bytes is None for e in entries)
    assert entries[0].url.endswith("Mr.Robot.S01.1080p.BluRay.x264-ROVERS%5brartv%5d/")


def test_parse_h5ai_listing_fixture():
    entries = parse_listing(
        (FIXTURES / "mr_robot_h5ai.html").read_text(encoding="utf-8"),
        "http://ftp4.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/",
    )
    # Trimmed fixture retains header + parent (ignored) + 5 data rows.
    assert len(entries) == 5
    assert all(e.is_dir for e in entries)
    assert entries[0].name == "(Un)Well (TV Series 2020-)"
    assert entries[0].modified is not None and entries[0].modified.year == 2020
    assert all(e.size_bytes is None for e in entries)  # h5ai folder sizes are empty
    assert all("_h5ai" not in e.url and "h5ai" not in e.name.lower() for e in entries)
    assert all("Parent Directory" != e.name for e in entries)
    assert entries[2].name == "11.22.63 (TV Mini-Series 2016)"
    assert entries[2].url.startswith("http://ftp4.circleftp.net/FILE/")


def test_parse_listing_sizes_and_ignored_links():
    html = """
    <html><body><table>
      <tr><td><a href="?C=N;O=D">Name</a></td></tr>
      <tr><td><a href="/_h5ai/public/css/styles.css">styles</a></td></tr>
      <tr><td><a href="https://larsjung.de/h5ai/">powered by h5ai</a></td></tr>
      <tr><td><a href="..">Parent Directory</a></td></tr>
      <tr><td><a href="a.mkv">a.mkv</a></td><td>2021-01-02 03:04</td><td>512M</td></tr>
      <tr><td><a href="b.mkv">b.mkv</a></td><td>2021-01-02 03:04</td><td>1.5K</td></tr>
      <tr><td><a href="c.mkv">c.mkv</a></td><td>&nbsp;</td><td>2048</td></tr>
      <tr><td><a href="My%20Folder%20%282020%29/">My Folder (2020)/</a></td><td>&nbsp;</td><td>  - </td></tr>
    </table></body></html>
    """
    entries = parse_listing(html, "http://ftp6.circleftp.net/FILE/x/")
    assert [e.name for e in entries] == ["a.mkv", "b.mkv", "c.mkv", "My Folder (2020)"]
    assert entries[0].size_bytes == 512 * 1024 * 1024
    assert entries[1].size_bytes == 1536
    assert entries[2].size_bytes == 2048
    assert entries[3].is_dir and entries[3].size_bytes is None
    assert entries[0].url == "http://ftp6.circleftp.net/FILE/x/a.mkv"
    assert entries[0].modified is not None and entries[0].modified.hour == 3
