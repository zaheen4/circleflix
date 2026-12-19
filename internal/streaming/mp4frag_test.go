package streaming

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testBox(typ string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(payload)+8))
	buf.WriteString(typ)
	buf.Write(payload)
	return buf.Bytes()
}

func testInitSegment() []byte {
	// tkhd v0: version/flags(4) + creation(4) + modification(4) + trackID(4)
	tkhdPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(tkhdPayload[12:16], 1)
	// mdhd v0: version/flags(4) + creation(4) + modification(4) + timescale(4)
	mdhdPayload := make([]byte, 16)
	binary.BigEndian.PutUint32(mdhdPayload[12:16], 16000)
	// hdlr: version/flags(4) + predefined(4) + handler_type(4)="vide"
	hdlrPayload := make([]byte, 12)
	copy(hdlrPayload[8:12], "vide")
	mdia := append(testBox("mdhd", mdhdPayload), testBox("hdlr", hdlrPayload)...)
	trak := append(testBox("tkhd", tkhdPayload), testBox("mdia", mdia)...)
	moov := testBox("moov", testBox("trak", trak))
	return append(testBox("ftyp", []byte("isom")), moov...)
}

func testFragment(tfdt uint64, ctts uint32) []byte {
	tfhdPayload := make([]byte, 8)
	binary.BigEndian.PutUint32(tfhdPayload[4:8], 1)
	tfdtPayload := make([]byte, 12)
	tfdtPayload[0] = 1 // version 1
	binary.BigEndian.PutUint64(tfdtPayload[4:12], tfdt)
	// trun v0, flags: data-offset(0x1) | sample-duration(0x100) | ctts(0x800)
	trunPayload := make([]byte, 20)
	trunPayload[2] = 0x09
	trunPayload[3] = 0x01
	binary.BigEndian.PutUint32(trunPayload[4:8], 1) // sample count
	// data-offset at [8:12] left 0; duration [12:16]; ctts [16:20]
	binary.BigEndian.PutUint32(trunPayload[12:16], 640)
	binary.BigEndian.PutUint32(trunPayload[16:20], ctts)
	trafInner := append(append(testBox("tfhd", tfhdPayload), testBox("tfdt", tfdtPayload)...), testBox("trun", trunPayload)...)
	moof := testBox("moof", testBox("traf", trafInner))
	return append(moof, testBox("mdat", []byte("sampledata"))...)
}

// TestSampleTrimLongGOP exercises sample trimming on a segment
// whose boundary has no keyframe at all (single fragment): the
// muxer emits one fragment for the whole encode, so fragment
// trimming cannot cut — sample trimming must drop samples past
// the window using ffprobe packet timestamps.
func TestSampleTrimLongGOP(t *testing.T) {
	ffmpeg, ffprobe := requireFFmpeg(t)
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mkv")
	runCmd(t, ffmpeg, "-y",
		"-f", "lavfi", "-i", "testsrc2=duration=30:size=128x96:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=30",
		"-map", "0:v", "-map", "1:a",
		"-c:v", "libx264", "-preset", "ultrafast", "-g", "250", "-sc_threshold", "0", "-c:a", "aac",
		clip)
	segDir := filepath.Join(dir, "seg")
	if err := os.MkdirAll(segDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initPath := filepath.Join(segDir, "init-seg00000.mp4")
	segPath := filepath.Join(segDir, "seg-00000.m4s")
	runCmd(t, ffmpeg, "-y", "-i", clip, "-t", "20",
		"-map", "0:v:0", "-map", "0:1", "-c:v", "copy", "-c:a", "aac", "-b:a", "160k", "-ac", "2", "-threads", "1",
		"-f", "segment", "-segment_format", "mp4",
		"-segment_format_options", "movflags=frag_keyframe+empty_moov+default_base_moof",
		"-segment_header_filename", initPath,
		"-individual_header_trailer", "0", "-reset_timestamps", "0",
		"-segment_time", "86400", "-segment_start_number", "0",
		filepath.Join(segDir, "seg-%05d.m4s"))
	mgr := NewManager(Options{CacheDir: filepath.Join(dir, "cache"), MaxBytes: 1 << 30})
	defer mgr.Shutdown(context.Background())
	presTicks, _, err := mgr.measurePacketPres(segPath, initPath)
	if err != nil {
		t.Fatalf("measurePacketPres: %v", err)
	}
	for id, ticks := range presTicks {
		t.Logf("track %d: %d packet timestamps, first=%d last=%d", id, len(ticks), ticks[0], ticks[len(ticks)-1])
	}
	if err := sampleTrimFile(segPath, initPath, 0, 9.75, 0, presTicks); err != nil {
		t.Fatalf("sampleTrimFile: %v", err)
	}
	span, _, valid, err := mgr.measureSpanFile(segPath, initPath)
	if err != nil {
		t.Fatalf("measureSpanFile: %v", err)
	}
	t.Logf("trimmed span=%v valid=%v", span, valid)
	if !valid || span < 9.3 || span > 10.2 {
		t.Errorf("span = %v valid=%v, want ~9.75 valid", span, valid)
	}
	// Packet count sanity: ~98 video packets at 10fps for 9.75s.
	concat, _ := os.ReadFile(initPath)
	segBytes, _ := os.ReadFile(segPath)
	probePath := filepath.Join(dir, "probe.mp4")
	if err := os.WriteFile(probePath, append(concat, segBytes...), 0o644); err != nil {
		t.Fatal(err)
	}
	out, perr := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0",
		"-show_packets", "-show_entries", "packet=pts_time", "-of", "csv=p=0", probePath).Output()
	if perr != nil {
		t.Fatalf("ffprobe trimmed: %v", perr)
	}
	n := 0
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	t.Logf("trimmed video packets=%d", n)
	if n < 80 || n > 120 {
		t.Errorf("video packets = %d, want ~98 for 9.75s at 10fps", n)
	}
	// tfdt must start at the grid timeline (0 here): parse the
	// first fragment's video tfdt from the trimmed segment.
	if frags := fragmentStarts(segBytes, 1); len(frags) == 0 {
		t.Errorf("no fragments in trimmed segment")
	} else if frags[0].tfdt > 16000 {
		t.Errorf("first fragment tfdt=%d ticks, want near 0 for grid start 0", frags[0].tfdt)
	}
	// The trimmed file must actually decode (sample-heavy trun
	// rewrite could corrupt sample layout silently).
	ffmpegPath := ffmpeg
	dec := exec.Command(ffmpegPath, "-v", "error", "-i", probePath, "-f", "null", "-")
	if out, derr := dec.CombinedOutput(); derr != nil {
		t.Errorf("decode of sample-trimmed segment failed: %v\n%s", derr, out)
	}
}

func TestTrimSegmentToWindowPresentationBound(t *testing.T) {
	// Fragment presentation starts (tfdt+ctts): 1344, 78096, 151344
	// ticks @16000 → rel diffs: frag2-frag1 = 76752 ticks = 4.797s
	// (the Dune seg880 shape: decode tfdt alone undershoots by the
	// reorder delta; presentation diff trails the grid by ~63ms,
	// inside the trim tolerance).
	seg := append(append(testFragment(0, 1344), testFragment(75750, 2346)...), testFragment(150000, 1344)...)
	out, found, err := trimSegmentToWindow(seg, testInitSegment(), 4.797, 100)
	if !found {
		t.Error("trim(4.797) found = false, want true (boundary fragment present)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(testFragment(0, 1344)) {
		t.Errorf("trimmed length = %d, want first fragment only (%d)", len(out), len(testFragment(0, 1344)))
	}
	// A window covering frag2 keeps it, drops frag3.
	out, found, err = trimSegmentToWindow(seg, testInitSegment(), 9.0, 100)
	if !found {
		t.Error("trim(9.0) found = false, want true")
	}
	if err != nil {
		t.Fatal(err)
	}
	want := len(testFragment(0, 1344)) + len(testFragment(75750, 2346))
	if len(out) != want {
		t.Errorf("trimmed(9s) length = %d, want %d", len(out), want)
	}
	// Window beyond all fragments: unchanged, found=false.
	out, found, err = trimSegmentToWindow(seg, testInitSegment(), 60, 100)
	if found {
		t.Error("trim(60) found = true, want false (no boundary fragment)")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(seg) {
		t.Errorf("trimmed(60s) length = %d, want unchanged %d", len(out), len(seg))
	}
}
