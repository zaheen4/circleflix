package main

import "testing"

func TestRelativeMemberMap(t *testing.T) {
	t.Parallel()
	got, err := relativeMemberMap([]memberPair{
		{"ffmpeg-n8/bin/ffmpeg", []byte("a")},
		{"ffmpeg-n8/LICENSE.txt", []byte("gpl")},
		{"top-level.txt", []byte("top")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(got["bin/ffmpeg"]) != "a" || string(got["LICENSE.txt"]) != "gpl" || string(got["top-level.txt"]) != "top" {
		t.Errorf("map = %v", got)
	}
	if _, err := relativeMemberMap([]memberPair{
		{"a/bin/x", []byte("1")},
		{"b/bin/x", []byte("2")},
	}); err == nil {
		t.Error("conflicting duplicate: want error, got nil")
	}
	if _, err := relativeMemberMap([]memberPair{
		{"a/bin/x", []byte("same")},
		{"b/bin/x", []byte("same")},
	}); err != nil {
		t.Errorf("identical duplicate: %v", err)
	}
}
