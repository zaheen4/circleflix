package api

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/zaheen4/circleflix/internal/db/sqlc"
	"github.com/zaheen4/circleflix/internal/playback"
	"github.com/zaheen4/circleflix/internal/scraper"
	"github.com/zaheen4/circleflix/internal/streaming"
)

const (
	engFolderURL = "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/Mr.%20Robot%20(TV%20Series%202015-2019)/"
	dubFolderURL = "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/Mr.%20Robot%20(TV%20Series%202015-2019)%20%5BDual%20Audio%5D%20%5BHin%2BEng%5D/"
	noEpFolder   = "http://ftp16.circleftp.net/FILE/Dubbed%20TV%20Series%20%26%20Shows/Mr.%20Robot%20(TV%20Series%202015-2019)%20NoEpisodes/"
	engS1E1URL   = "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/Mr.%20Robot%20(TV%20Series%202015-2019)/Season%201%201080p/mr.robot.s01e01.1080p.bluray.x264-rovers.mkv"
	engS1E2URL   = "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/Mr.%20Robot%20(TV%20Series%202015-2019)/Season%201%201080p/mr.robot.s01e02.1080p.bluray.x264-rovers.mkv"
)

type mergeRoundTripFunc func(r *http.Request) (*http.Response, error)

func (f mergeRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func mergeListing(rows ...string) string {
	return `<html><body><table>` + strings.Join(rows, "") + `</table></body></html>`
}

func mergeRow(href, size string) string {
	return fmt.Sprintf(`<tr><td><a href="%s">x</a></td><td>2024-01-02 03:04</td><td>%s</td></tr>`, href, size)
}

func mergeResponse(body string) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func mergeTransport() http.RoundTripper {
	return mergeRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		p := r.URL.Path
		switch {
		case strings.Contains(p, "NoEpisodes"):
			return mergeResponse(mergeListing(mergeRow("trailer.mkv", "50M"))), nil
		case strings.Contains(p, "[Dual Audio]") && strings.HasSuffix(p, "Season 1 1080p/"):
			return mergeResponse(mergeListing(
				mergeRow("Mr.Robot.S01E01.eps1.0_hellofriend.mov.1080p.AMZN.WEB-DL.DD+5.1.H.264-Telly.mkv", "2G"),
				mergeRow("Mr.Robot.S01E02.eps1.1_ones-and-zer0es.mpeg.1080p.AMZN.WEB-DL.DD+5.1.H.264-Telly.mkv", "2G"),
				mergeRow("Mr.Robot.S01E03.eps1.2_d3bug.mkv.1080p.AMZN.WEB-DL.DD+5.1.H.264-Telly.mkv", "2G"),
			)), nil
		case strings.Contains(p, "[Dual Audio]"):
			return mergeResponse(mergeListing(mergeRow("Season%201%201080p/", "-"))), nil
		case strings.Contains(p, "John Wick Chapter 4"):
			return mergeResponse(mergeListing(
				mergeRow("John Wick Chapter 4 (2023) 1080p BluRay [Multi Audio] [Hin+Eng+Tam+Tel] DDP5.1 ESub x264.mkv", "4G"),
			)), nil
		case strings.Contains(p, "Mr. Robot") && strings.HasSuffix(p, "Season 1 1080p/"):
			return mergeResponse(mergeListing(
				mergeRow("mr.robot.s01e01.1080p.bluray.x264-rovers.mkv", "5G"),
				mergeRow("mr.robot.s01e02.1080p.bluray.x264-rovers.mkv", "5G"),
			)), nil
		case strings.Contains(p, "Mr. Robot") && strings.HasSuffix(p, "Season 4 1080p/"):
			return mergeResponse(mergeListing(
				mergeRow("mr.robot.s04e01.1080p.bluray.x264-rovers.mkv", "5G"),
			)), nil
		case strings.Contains(p, "Mr. Robot"):
			return mergeResponse(mergeListing(
				mergeRow("Season%201%201080p/", "-"),
				mergeRow("Season%204%201080p/", "-"),
			)), nil
		}
		return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("nope"))}, nil
	})
}

func newMergeEnv(t *testing.T) *playbackTestEnv {
	t.Helper()
	env := newPlaybackEnv(t, playback.Options{}, streaming.Options{MaxBytes: 1 << 30})
	env.server.deps.Scraper = &scraper.Client{
		HTTP: &http.Client{
			Transport: mergeTransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		RetryDelay: time.Millisecond,
	}
	return env
}

func seedMrRobotEnglish(t *testing.T, env *playbackTestEnv) (sqlc.Title, sqlc.Episode, sqlc.Episode, sqlc.Episode) {
	t.Helper()
	ctx := context.Background()
	title, err := env.queries.InsertTitle(ctx, sqlc.InsertTitleParams{
		Kind: "tv", Name: "Mr. Robot", Genres: `["Drama"]`,
		Year:      sql.NullInt64{Int64: 2015, Valid: true},
		TmdbID:    sql.NullInt64{Int64: 62560, Valid: true},
		SourceUrl: sql.NullString{String: engFolderURL, Valid: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.queries.InsertSource(ctx, sqlc.InsertSourceParams{
		TitleID: title.ID, BaseUrl: engFolderURL,
		Host: sql.NullString{String: "ftp6.circleftp.net", Valid: true}, IsPreferred: true,
	}); err != nil {
		t.Fatal(err)
	}
	mkEp := func(season, number int64, fileURL, status string, progress int64) sqlc.Episode {
		ep, err := env.queries.InsertEpisode(ctx, sqlc.InsertEpisodeParams{
			TitleID:         title.ID,
			SeasonNumber:    sql.NullInt64{Int64: season, Valid: true},
			Number:          sql.NullInt64{Int64: number, Valid: true},
			Filename:        sql.NullString{String: fileURL[strings.LastIndex(fileURL, "/")+1:], Valid: true},
			FileUrl:         sql.NullString{String: fileURL, Valid: true},
			Host:            sql.NullString{String: "ftp6.circleftp.net", Valid: true},
			Status:          status,
			ProgressSeconds: progress,
		})
		if err != nil {
			t.Fatal(err)
		}
		return ep
	}
	e1 := mkEp(1, 1, engS1E1URL, "downloaded", 500)
	watched := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	if _, err := env.db.ExecContext(ctx, `UPDATE episodes SET watched_at=? WHERE id=?`, watched, e1.ID); err != nil {
		t.Fatal(err)
	}
	e1, _ = env.queries.GetEpisode(ctx, e1.ID)
	if _, err := env.queries.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
		EpisodeID: sql.NullInt64{Int64: e1.ID, Valid: true}, TitleID: title.ID,
		Url: engS1E1URL, DestPath: "/tmp/e1.mkv", Status: "complete", BytesDownloaded: 100,
	}); err != nil {
		t.Fatal(err)
	}
	e2 := mkEp(1, 2, engS1E2URL, "available", 0)
	e4 := mkEp(4, 1, "http://ftp6.circleftp.net/FILE/English%20%26%20Foreign%20TV%20Series/Mr.%20Robot%20(TV%20Series%202015-2019)/Season%204%201080p/mr.robot.s04e01.1080p.bluray.x264-rovers.mkv", "available", 0)
	return title, e1, e2, e4
}

func episodesBySlot(t *testing.T, env *playbackTestEnv, titleID, season, number int64) []sqlc.Episode {
	t.Helper()
	all, err := env.queries.ListEpisodesByTitle(context.Background(), titleID)
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlc.Episode
	for _, ep := range all {
		if ep.SeasonNumber.Valid && ep.SeasonNumber.Int64 == season && ep.Number.Valid && ep.Number.Int64 == number {
			out = append(out, ep)
		}
	}
	return out
}

func robotTitles(t *testing.T, env *playbackTestEnv) []sqlc.Title {
	t.Helper()
	titles, err := env.queries.ListTitles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out []sqlc.Title
	for _, title := range titles {
		if strings.Contains(strings.ToLower(title.Name), "robot") {
			out = append(out, title)
		}
	}
	return out
}

func TestAddTitleMergeSecondSource(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	ctx := context.Background()
	title, e1, e2, e4 := seedMrRobotEnglish(t, env)

	// Paused job on the old S1E2 copy: must be cancelled by the merge.
	pausedJob, err := env.queries.InsertDownloadJob(ctx, sqlc.InsertDownloadJobParams{
		EpisodeID: sql.NullInt64{Int64: e2.ID, Valid: true}, TitleID: title.ID,
		Url: engS1E2URL, DestPath: "/tmp/e2.mkv", Status: "paused",
	})
	if err != nil {
		t.Fatal(err)
	}

	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, dubFolderURL), loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("add dub source = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 1 {
		t.Fatalf("robot titles = %d, want exactly 1 (merged)", len(got))
	}
	gotTitle, err := env.queries.GetTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotTitle.SourceUrl.Valid || gotTitle.SourceUrl.String != dubFolderURL {
		t.Errorf("source_url = %v, want %s", gotTitle.SourceUrl, dubFolderURL)
	}
	sources, err := env.queries.ListSourcesByTitle(ctx, title.ID)
	if err != nil {
		t.Fatal(err)
	}
	preferred := map[string]bool{}
	for _, src := range sources {
		if src.Host.Valid {
			preferred[src.Host.String] = src.IsPreferred
		}
	}
	if !preferred["ftp16.circleftp.net"] || preferred["ftp6.circleftp.net"] {
		t.Errorf("source preference = %v, want ftp16 preferred only", preferred)
	}

	s1e1 := episodesBySlot(t, env, title.ID, 1, 1)
	if len(s1e1) != 2 {
		t.Fatalf("S1E1 copies = %d, want 2 (old + dub)", len(s1e1))
	}
	var primary, old sqlc.Episode
	for _, ep := range s1e1 {
		if ep.ID == e1.ID {
			old = ep
		} else {
			primary = ep
		}
	}
	if primary.Status == "superseded" || primary.ProgressSeconds != 500 || !primary.WatchedAt.Valid {
		t.Errorf("new primary = status %s progress %d watched %v, want available/500/set",
			primary.Status, primary.ProgressSeconds, primary.WatchedAt)
	}
	if !strings.Contains(primary.FileUrl.String, "Telly") {
		t.Errorf("new primary file_url = %q, want Telly dub file", primary.FileUrl.String)
	}
	if old.Status != "superseded" || old.ProgressSeconds != 0 || old.WatchedAt.Valid {
		t.Errorf("old copy = status %s progress %d watched %v, want superseded/0/null",
			old.Status, old.ProgressSeconds, old.WatchedAt)
	}
	if got := episodesBySlot(t, env, title.ID, 1, 3); len(got) != 1 || got[0].Status == "superseded" {
		t.Errorf("S1E3 (new-only) = %+v, want single primary row", got)
	}
	if got := episodesBySlot(t, env, title.ID, 4, 1); len(got) != 1 || got[0].ID != e4.ID || got[0].Status == "superseded" {
		t.Errorf("S4E1 (old-only) = %+v, want untouched primary row %d", got, e4.ID)
	}
	job, err := env.queries.GetDownloadJob(ctx, pausedJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	if job.Status != "error" {
		t.Errorf("paused job status = %s, want error (cancelled by merge)", job.Status)
	}

	// Re-adding the old English source promotes its existing copies
	// back instead of inserting duplicates.
	rec = doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, engFolderURL), loopbackAddr)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-add english source = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 1 {
		t.Fatalf("after re-add robot titles = %d, want 1", len(got))
	}
	s1e1 = episodesBySlot(t, env, title.ID, 1, 1)
	if len(s1e1) != 2 {
		t.Fatalf("after re-add S1E1 copies = %d, want 2 (promoted, not inserted)", len(s1e1))
	}
	for _, ep := range s1e1 {
		if ep.ID == e1.ID {
			if ep.Status != "downloaded" {
				t.Errorf("re-promoted english copy status = %s, want downloaded (complete job kept)", ep.Status)
			}
			if ep.ProgressSeconds != 500 || !ep.WatchedAt.Valid {
				t.Errorf("re-promoted copy progress/watched = %d/%v, want 500/set (history migrated back)",
					ep.ProgressSeconds, ep.WatchedAt)
			}
		} else if ep.Status != "superseded" {
			t.Errorf("dub copy after re-add status = %s, want superseded", ep.Status)
		}
	}
}

func TestAddTitleMergeSeparateTitleEscape(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	seedMrRobotEnglish(t, env)
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q,"as_separate_title":true}`, dubFolderURL), loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add separate = %d (%s), want 201", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 2 {
		t.Fatalf("robot titles = %d, want 2 (separate escape)", len(got))
	}
}

func TestAddTitleMergeCandidateVeto(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	title, _, _, _ := seedMrRobotEnglish(t, env)
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q,"metadata_candidate":{"external_source":"tmdb","external_id":99999,"name":"Mr Robot","year":2015}}`, dubFolderURL),
		loopbackAddr)
	if rec.Code != http.StatusCreated {
		t.Fatalf("vetoed add = %d (%s), want 201 (separate insert)", rec.Code, rec.Body.String())
	}
	if got := robotTitles(t, env); len(got) != 2 {
		t.Fatalf("robot titles = %d, want 2 (veto → separate)", len(got))
	}
	gotTitle, err := env.queries.GetTitle(context.Background(), title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotTitle.SourceUrl.Valid || gotTitle.SourceUrl.String != engFolderURL {
		t.Errorf("existing source_url = %v, want unchanged %s", gotTitle.SourceUrl, engFolderURL)
	}
}

func TestAddTitleMergeAllUnmatchedFallsBack(t *testing.T) {
	t.Parallel()
	env := newMergeEnv(t)
	title, _, _, _ := seedMrRobotEnglish(t, env)
	rec := doPlayback(env.handler, http.MethodPost, "/api/titles",
		fmt.Sprintf(`{"source_url":%q}`, noEpFolder), loopbackAddr)
	if rec.Code >= 400 {
		t.Fatalf("all-unmatched add = %d (%s), want non-error fallback", rec.Code, rec.Body.String())
	}
	gotTitle, err := env.queries.GetTitle(context.Background(), title.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !gotTitle.SourceUrl.Valid || gotTitle.SourceUrl.String != engFolderURL {
		t.Errorf("existing source_url = %v, want unchanged %s (no partial merge)", gotTitle.SourceUrl, engFolderURL)
	}
}
