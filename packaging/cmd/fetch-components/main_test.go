package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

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

func TestContainedJoinRejectsEscape(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	for _, rel := range []string{"../escape", "a/../../escape", "/etc/passwd"} {
		if _, err := containedJoin(base, rel); err == nil {
			t.Errorf("containedJoin(%q) = nil error, want escape rejection", rel)
		}
	}
	got, err := containedJoin(base, "sub/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(base, "sub", "file.txt"); got != want {
		t.Errorf("containedJoin = %q, want %q", got, want)
	}
}

func TestCheckSevenZMembers(t *testing.T) {
	t.Parallel()
	header := "Path = /home/runner/cache/mpv.7z\nType = 7z\n\n"
	tests := []struct {
		name    string
		listOut string
		wantErr bool
	}{
		{
			name:    "archive header path is not a member",
			listOut: header + "Path = mpv/mpv\n\nPath = mpv/doc/manual.pdf\n",
		},
		{
			name:    "windows member separators pass",
			listOut: header + "Path = mpv\\mpv.exe\n",
		},
		{
			name:    "parent escape rejected",
			listOut: header + "Path = ../evil\n",
			wantErr: true,
		},
		{
			name:    "nested parent escape rejected",
			listOut: header + "Path = mpv/../../evil\n",
			wantErr: true,
		},
		{
			name:    "absolute member rejected",
			listOut: header + "Path = /etc/passwd\n",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := checkSevenZMembers(tt.listOut, "/home/runner/cache/mpv.7z")
			if tt.wantErr && err == nil {
				t.Errorf("checkSevenZMembers = nil, want escape rejection")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("checkSevenZMembers = %v, want nil", err)
			}
		})
	}
}

func TestFetchVerifiedRejectsEmptyPin(t *testing.T) {
	t.Parallel()
	err := fetchVerified("http://127.0.0.1:1/unused", filepath.Join(t.TempDir(), "x.bin"), "")
	if err == nil {
		t.Fatal("empty sha pin: want error, got nil")
	}
}

func TestStageAria2RejectsDuplicateBasenameConflict(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "aria2.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, content := range map[string]string{
		"a/aria2c.exe": "one",
		"b/aria2c.exe": "two",
		"a/COPYING":    " MIT ",
	} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	m := component{ArchiveMember: archiveMembers{Binary: "aria2c.exe", Licenses: []string{"COPYING"}}}
	if _, err := stageAria2(archive, m, filepath.Join(dir, "staging")); err == nil {
		t.Fatal("conflicting duplicate basename: want error, got nil")
	}
}
