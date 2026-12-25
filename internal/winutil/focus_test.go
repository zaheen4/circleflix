package winutil

import "testing"

func TestTitleMatchesWindow(t *testing.T) {
	t.Parallel()
	tests := []struct {
		window string
		want   bool
	}{
		{"CircleFlix", true},
		{"CircleFlix - Personal", true},
		{"CircleFlix | Home", true},
		{"GitHub - zaheen4/circleflix", false},
		{"CircleFlixian", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := TitleMatchesWindow(tt.window, "CircleFlix"); got != tt.want {
			t.Errorf("TitleMatchesWindow(%q) = %v, want %v", tt.window, got, tt.want)
		}
	}
}

func TestIsBrowserImage(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"msedge.exe", "Chrome.EXE", "firefox.exe"} {
		if !IsBrowserImage(name) {
			t.Errorf("IsBrowserImage(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"vlc.exe", "notepad.exe", ""} {
		if IsBrowserImage(name) {
			t.Errorf("IsBrowserImage(%q) = true, want false", name)
		}
	}
}

func TestShowWindowCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		iconic, zoomed bool
		want           int
	}{
		{"visible normal", false, false, 0},
		{"visible maximized", false, true, 0},
		{"minimized previously maximized", true, false, 9},
		{"iconic and zoomed race", true, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ShowWindowCommand(tt.iconic, tt.zoomed); got != tt.want {
				t.Errorf("ShowWindowCommand(iconic=%v, zoomed=%v) = %d, want %d",
					tt.iconic, tt.zoomed, got, tt.want)
			}
		})
	}
}
