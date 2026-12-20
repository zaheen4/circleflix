package streaming

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseChapters(t *testing.T) {
	t.Parallel()

	t.Run("valid entries with and without title/id", func(t *testing.T) {
		t.Parallel()
		raw := map[string]any{
			"chapters": []any{
				map[string]any{
					"id": float64(7), "start_time": "0.000000", "end_time": "600.500000",
					"tags": map[string]any{"title": "Intro"},
				},
				map[string]any{
					"start_time": "600.500000", "end_time": "1200.000000",
				},
			},
		}
		got := parseChapters(raw)
		if len(got) != 2 {
			t.Fatalf("chapters = %+v, want 2", got)
		}
		if got[0].Index != 7 {
			t.Errorf("chapters[0].Index = %d, want 7 from id field", got[0].Index)
		}
		if got[0].StartSeconds != 0 || got[0].EndSeconds != 600.5 {
			t.Errorf("chapters[0] times = %v..%v, want 0..600.5", got[0].StartSeconds, got[0].EndSeconds)
		}
		if got[0].Title == nil || *got[0].Title != "Intro" {
			t.Errorf("chapters[0].Title = %v, want Intro", got[0].Title)
		}
		if got[1].Index != 1 {
			t.Errorf("chapters[1].Index = %d, want 1 (array position)", got[1].Index)
		}
		if got[1].Title != nil {
			t.Errorf("chapters[1].Title = %v, want nil (no tags.title)", *got[1].Title)
		}
	})

	t.Run("malformed entries skipped, position preserved", func(t *testing.T) {
		t.Parallel()
		raw := map[string]any{
			"chapters": []any{
				map[string]any{"start_time": "bogus", "end_time": "10.000000"},
				"not-a-map",
				map[string]any{"start_time": "20.000000", "end_time": "30.500000"},
			},
		}
		got := parseChapters(raw)
		if len(got) != 1 {
			t.Fatalf("chapters = %+v, want 1 valid", got)
		}
		if got[0].Index != 2 {
			t.Errorf("kept chapter Index = %d, want array position 2", got[0].Index)
		}
		if got[0].StartSeconds != 20 || got[0].EndSeconds != 30.5 {
			t.Errorf("kept chapter times = %v..%v, want 20..30.5", got[0].StartSeconds, got[0].EndSeconds)
		}
	})

	for _, tc := range []struct {
		name string
		raw  map[string]any
	}{
		{"missing chapters", map[string]any{}},
		{"non-array chapters", map[string]any{"chapters": "nope"}},
		{"null chapters", map[string]any{"chapters": nil}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseChapters(tc.raw)
			if got == nil {
				t.Error("parseChapters returned nil, want empty non-nil slice")
			}
			if len(got) != 0 {
				t.Errorf("len = %d, want 0", len(got))
			}
		})
	}
}

func TestTrackDispositionFlags(t *testing.T) {
	t.Parallel()
	lang := "eng"
	pd := &ProbeData{Streams: []Stream{
		{Index: 1, CodecName: "aac", CodecType: "audio",
			Tags:        map[string]any{"language": lang},
			Disposition: map[string]any{"default": float64(0), "original": float64(1)}},
		{Index: 2, CodecName: "subrip", CodecType: "subtitle",
			Tags:        map[string]any{"language": lang},
			Disposition: map[string]any{"forced": float64(1), "hearing_impaired": true}},
		{Index: 3, CodecName: "aac", CodecType: "audio"},
	}}
	got := pd.Tracks()
	if len(got.Audio) != 2 || len(got.Subtitles) != 1 {
		t.Fatalf("tracks = %+v, want 2 audio + 1 subtitle", got)
	}
	if !got.Audio[0].Original || got.Audio[0].Default {
		t.Errorf("audio[0] = %+v, want original=true default=false", got.Audio[0])
	}
	if !got.Subtitles[0].Forced || !got.Subtitles[0].HearingImpaired {
		t.Errorf("subtitle[0] = %+v, want forced+hearing_impaired", got.Subtitles[0])
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	// Additive fields appear only when true (parity payloads unchanged).
	if !strings.Contains(string(data), `"original":true`) ||
		!strings.Contains(string(data), `"forced":true`) ||
		!strings.Contains(string(data), `"hearing_impaired":true`) {
		t.Errorf("tracks JSON = %s, want disposition flags present", data)
	}
	plain, err := json.Marshal((&ProbeData{}).Tracks())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "original") {
		t.Errorf("empty tracks JSON = %s, want no disposition keys", plain)
	}
}

func TestTracksChaptersJSON(t *testing.T) {
	t.Parallel()

	// No chapters: key omitted entirely (Python parity — the field
	// is absent, not "chapters":[]); audio/subtitles stay [].
	empty := (&ProbeData{}).Tracks()
	data, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"chapters"`) {
		t.Errorf("empty tracks JSON = %s, want no chapters key (omit-when-empty)", data)
	}
	if !strings.Contains(string(data), `"audio":[]`) || !strings.Contains(string(data), `"subtitles":[]`) {
		t.Errorf("empty tracks JSON = %s, want audio/subtitles as []", data)
	}

	// Populated chapters carry through with exact fields.
	title := "Chapter Two"
	pd := &ProbeData{Chapters: []Chapter{
		{Index: 2, StartSeconds: 600.5, EndSeconds: 1200, Title: &title},
	}}
	data, err = json.Marshal(pd.Tracks())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"chapters":[{"index":2,"start_seconds":600.5,"end_seconds":1200,"title":"Chapter Two"}]`,
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("tracks JSON = %s, want containing %s", data, want)
		}
	}
}
