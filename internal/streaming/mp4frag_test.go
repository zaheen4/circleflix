package streaming

import (
	"bytes"
	"encoding/binary"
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

func TestTrimSegmentToWindowPresentationBound(t *testing.T) {
	// Fragment presentation starts (tfdt+ctts): 1344, 78096, 151344
	// ticks @16000 → rel diffs: frag2-frag1 = 76752 ticks = 4.797s
	// (the Dune seg880 shape: decode tfdt alone undershoots by the
	// reorder delta; presentation diff trails the grid by ~63ms,
	// inside the trim tolerance).
	seg := append(append(testFragment(0, 1344), testFragment(75750, 2346)...), testFragment(150000, 1344)...)
	out, found, err := trimSegmentToWindow(seg, testInitSegment(), 4.797)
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
	out, found, err = trimSegmentToWindow(seg, testInitSegment(), 9.0)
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
	out, found, err = trimSegmentToWindow(seg, testInitSegment(), 60)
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
