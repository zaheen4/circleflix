package streaming

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
)

// Minimal ISO-BMFF fragment parsing for VOD segment trimming: locate
// each moof fragment's byte range and its video track tfdt, so a
// generously-encoded segment can be truncated at the first fragment
// starting at/after the desired window end. Fragments are written
// per keyframe (frag_keyframe), so fragment starts are exactly the
// segment-boundary keyframes.

// mp4Box is one top-level (or nested) box header position.
type mp4Box struct {
	typ    string
	offset int64
	size   int64 // total box size including header
}

func scanBoxes(data []byte, start, end int64) []mp4Box {
	var out []mp4Box
	for i := start; i+8 <= end; {
		size := int64(binary.BigEndian.Uint32(data[i : i+4]))
		typ := string(data[i+4 : i+8])
		hdr := int64(8)
		if size == 1 {
			if i+16 > end {
				break
			}
			size = int64(binary.BigEndian.Uint64(data[i+8 : i+16]))
			hdr = 16
		} else if size == 0 {
			size = end - i
		}
		if size < hdr || i+size > end && typ != "mdat" {
			// Tolerate a truncated final box by clamping.
			if i+size > end {
				size = end - i
			}
			if size < hdr {
				break
			}
		}
		out = append(out, mp4Box{typ: typ, offset: i, size: size})
		_ = hdr
		i += size
	}
	return out
}

// boxContentRange returns the content (post-header) range of a box.
func boxContentRange(data []byte, b mp4Box) (int64, int64) {
	hdr := int64(8)
	if b.size >= 1 && int64(binary.BigEndian.Uint32(data[b.offset:b.offset+4])) == 1 {
		hdr = 16
	}
	return b.offset + hdr, b.offset + b.size
}

type trakInfo struct {
	trackID   uint32
	handler   string
	timescale uint32
}

// parseInitTracks reads track_id/handler/timescale per trak from an
// init segment's moov.
func parseInitTracks(data []byte) ([]trakInfo, error) {
	var tracks []trakInfo
	for _, top := range scanBoxes(data, 0, int64(len(data))) {
		if top.typ != "moov" {
			continue
		}
		s, e := boxContentRange(data, top)
		for _, child := range scanBoxes(data, s, e) {
			if child.typ != "trak" {
				continue
			}
			var ti trakInfo
			ts, te := boxContentRange(data, child)
			for _, tc := range scanBoxes(data, ts, te) {
				cs, ce := boxContentRange(data, tc)
				switch tc.typ {
				case "tkhd":
					if ce-cs >= 12 {
						ver := data[cs]
						if ver == 1 {
							ti.trackID = binary.BigEndian.Uint32(data[cs+20 : cs+24])
						} else {
							ti.trackID = binary.BigEndian.Uint32(data[cs+12 : cs+16])
						}
					}
				case "mdia":
					for _, mc := range scanBoxes(data, cs, ce) {
						ms, me := boxContentRange(data, mc)
						switch mc.typ {
						case "hdlr":
							if me-ms >= 12 {
								ti.handler = string(data[ms+8 : ms+12])
							}
						case "mdhd":
							var off int64 = 12
							if me-ms >= 1 && data[ms] == 1 {
								off = 20
							}
							if me-ms >= off+4 {
								ti.timescale = binary.BigEndian.Uint32(data[ms+off : ms+off+4])
							}
						}
					}
				}
			}
			tracks = append(tracks, ti)
		}
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("no tracks in init segment")
	}
	return tracks, nil
}

// videoTrack returns the video trak (handler "vide"), defaulting to
// the first track.
func videoTrack(tracks []trakInfo) trakInfo {
	for _, t := range tracks {
		if t.handler == "vide" {
			return t
		}
	}
	return tracks[0]
}

// firstSampleCTOffset returns the composition time offset of the
// first sample in a trun box (0 when absent).
func firstSampleCTOffset(data []byte, cs, ce int64) int64 {
	if ce-cs < 12 {
		return 0
	}
	ver := data[cs]
	flags := uint32(data[cs+1])<<16 | uint32(data[cs+2])<<8 | uint32(data[cs+3])
	off := cs + 8 // version/flags + sample_count
	if flags&0x001 != 0 {
		off += 4 // data-offset
	}
	if flags&0x004 != 0 {
		off += 4 // first-sample-flags
	}
	if flags&0x100 != 0 {
		off += 4 // sample_duration
	}
	if flags&0x200 != 0 {
		off += 4 // sample_size
	}
	if flags&0x400 != 0 {
		off += 4 // sample_flags
	}
	if flags&0x800 != 0 && off+4 <= ce {
		if ver == 1 {
			return int64(int32(binary.BigEndian.Uint32(data[off : off+4])))
		}
		return int64(binary.BigEndian.Uint32(data[off : off+4]))
	}
	return 0
}

type fragmentInfo struct {
	offset int64
	tfdt   uint64 // presentation start (tfdt + first-sample ctts)
}

// fragmentStarts returns, per moof fragment in segment data, its
// byte offset and the video track's presentation start (tfdt +
// first-sample composition offset, in video ticks). Fragments are
// per-keyframe, so presentation starts are keyframe PTS values —
// the domain the segment grid lives in (tfdt alone is decode time
// and trails presentation by the B-frame reorder depth).
func fragmentStarts(data []byte, videoID uint32) []fragmentInfo {
	var frags []fragmentInfo
	for _, top := range scanBoxes(data, 0, int64(len(data))) {
		if top.typ != "moof" {
			continue
		}
		s, e := boxContentRange(data, top)
		for _, traf := range scanBoxes(data, s, e) {
			if traf.typ != "traf" {
				continue
			}
			ts, te := boxContentRange(data, traf)
			var trackID uint32
			var tfdt uint64
			var ctts int64
			haveTFDT := false
			for _, tc := range scanBoxes(data, ts, te) {
				cs, ce := boxContentRange(data, tc)
				switch tc.typ {
				case "tfhd":
					if ce-cs >= 8 {
						trackID = binary.BigEndian.Uint32(data[cs+4 : cs+8])
					}
				case "tfdt":
					if ce-cs >= 8 {
						if data[cs] == 1 {
							tfdt = binary.BigEndian.Uint64(data[cs+4 : cs+12])
						} else {
							tfdt = uint64(binary.BigEndian.Uint32(data[cs+4 : cs+8]))
						}
						haveTFDT = true
					}
				case "trun":
					ctts = firstSampleCTOffset(data, cs, ce)
				}
			}
			if haveTFDT && trackID == videoID {
				pres := int64(tfdt) + ctts
				if pres < 0 {
					pres = 0
				}
				frags = append(frags, fragmentInfo{offset: top.offset, tfdt: uint64(pres)})
			}
		}
	}
	return frags
}

// ---- Sample-accurate trimming -------------------------------------------
//
// Some boundary keyframes do not start a new fragment in the
// segment muxer (open-GOP leading pictures), so fragment-level
// trimming cannot cut there and the segment overshoots its
// window by seconds. Sample trimming drops individual samples
// whose presentation time is at/after the window end and rebuilds
// the trun/mdat layout. Presentation times come from ffprobe
// packet lists (authoritative demuxer view, aligned by decode
// order); parser-derived durations are unreliable for
// segment-muxer output (garbage tfhd defaults).

type segSample struct {
	offset       int64
	size         uint32
	pres         int64 // presentation time, track ticks
	durPresent   bool
	dur          uint32
	sizePresent  bool
	flagsPresent bool
	flags        uint32
	cttsPresent  bool
	ctts         int32
}

type trafLayout struct {
	trackID   uint32
	timescale uint32
	tfdt      uint64
	defDur    uint32
	defSize   uint32
	trunVer   byte
	trunFlags uint32
	samples   []segSample
	firstPres int64
	haveFirst bool
	tfhdBox   []byte
	tfdtBox   []byte
}

// shiftedTfdtBox returns the tfdt box with its base media decode
// time replaced by newTfdt (absolute grid timeline). Version 0
// boxes upgrade to version 1 when the value no longer fits.
func shiftedTfdtBox(orig []byte, newTfdt uint64) []byte {
	if len(orig) < 12 {
		return orig
	}
	ver := orig[8]
	var cur uint64
	if ver == 1 {
		if len(orig) < 20 {
			return orig
		}
		cur = binary.BigEndian.Uint64(orig[12:20])
	} else {
		if len(orig) < 16 {
			return orig
		}
		cur = uint64(binary.BigEndian.Uint32(orig[12:16]))
	}
	if cur == newTfdt {
		return orig
	}
	payload := make([]byte, 4)
	copy(payload, orig[8:12])
	if ver == 1 || newTfdt > 0xffffffff {
		payload[0] = 1
		var vb [8]byte
		binary.BigEndian.PutUint64(vb[:], newTfdt)
		payload = append(payload, vb[:]...)
	} else {
		var vb [4]byte
		binary.BigEndian.PutUint32(vb[:], uint32(newTfdt))
		payload = append(payload, vb[:]...)
	}
	return makeBox("tfdt", payload)
}

// shiftAllTfdt rewrites every tfdt in a segment buffer by
// deltaSec * track timescale (in-place sizing for v1 boxes;
// v0 boxes are rebuilt only when the value changes length class
// via shiftedTfdtBox on the whole buffer copy). Used by the
// fragment-trim fallback path.
func shiftAllTfdt(data []byte, tracks []trakInfo, deltaSec float64) []byte {
	if deltaSec == 0 {
		return data
	}
	tsOf := map[uint32]uint32{}
	for _, t := range tracks {
		tsOf[t.trackID] = t.timescale
	}
	out := append([]byte(nil), data...)
	for _, top := range scanBoxes(out, 0, int64(len(out))) {
		if top.typ != "moof" {
			continue
		}
		s0, e0 := boxContentRange(out, top)
		for _, traf := range scanBoxes(out, s0, e0) {
			if traf.typ != "traf" {
				continue
			}
			ts, te := boxContentRange(out, traf)
			var trackID uint32
			var tfdtOff int64 = -1
			var tfdtVal uint64
			var tfdtVer byte
			for _, tc := range scanBoxes(out, ts, te) {
				cs, ce := boxContentRange(out, tc)
				switch tc.typ {
				case "tfhd":
					if ce-cs >= 8 {
						trackID = binary.BigEndian.Uint32(out[cs+4 : cs+8])
					}
				case "tfdt":
					tfdtOff = tc.offset
					tfdtVer = out[cs]
					if tfdtVer == 1 && ce-cs >= 12 {
						tfdtVal = binary.BigEndian.Uint64(out[cs+4 : cs+12])
					} else if ce-cs >= 8 {
						tfdtVal = uint64(binary.BigEndian.Uint32(out[cs+4 : cs+8]))
					}
				}
			}
			ts2 := tsOf[trackID]
			if tfdtOff < 0 || ts2 == 0 {
				continue
			}
			delta := int64(deltaSec*float64(ts2) + 0.5)
			if float64(deltaSec) < 0 {
				delta = int64(deltaSec*float64(ts2) - 0.5)
			}
			nv := int64(tfdtVal) + delta
			if nv < 0 {
				nv = 0
			}
			// In-place patch (v1 always; v0 only when it still fits).
			if tfdtVer == 1 {
				binary.BigEndian.PutUint64(out[tfdtOff+12:tfdtOff+20], uint64(nv))
			} else if nv <= 0xffffffff {
				binary.BigEndian.PutUint32(out[tfdtOff+12:tfdtOff+16], uint32(nv))
			}
		}
	}
	return out
}

// parseTrafSamples extracts samples (file offsets and presentation
// times) from one traf's tfhd/tfdt/trun boxes. Presentation times
// come from presTicks[trackID] (ffprobe packet pts in decode
// order) when available, else tfdt + cumulative durations +
// ctts derived locally.
func parseTrafSamples(data []byte, traf mp4Box, moofStart int64, timescaleOf map[uint32]uint32, presTicks map[uint32][]int64, presCounters map[uint32]int) *trafLayout {
	ts, te := boxContentRange(data, traf)
	tl := &trafLayout{}
	var tfdt uint64
	var dataOffset int64
	haveDataOffset := false
	sampleCursor := int64(-1)
	for _, tc := range scanBoxes(data, ts, te) {
		cs, ce := boxContentRange(data, tc)
		switch tc.typ {
		case "tfhd":
			tl.tfhdBox = append([]byte(nil), data[tc.offset:tc.offset+tc.size]...)
			if ce-cs >= 8 {
				tl.trackID = binary.BigEndian.Uint32(data[cs+4 : cs+8])
			}
			flags := uint32(data[cs+1])<<16 | uint32(data[cs+2])<<8 | uint32(data[cs+3])
			off := cs + 8
			if flags&0x1 != 0 {
				off += 8
			}
			if flags&0x2 != 0 {
				off += 4
			}
			if flags&0x8 != 0 && off+4 <= ce {
				tl.defDur = binary.BigEndian.Uint32(data[off : off+4])
				off += 4
			}
			if flags&0x10 != 0 && off+4 <= ce {
				tl.defSize = binary.BigEndian.Uint32(data[off : off+4])
			}
		case "tfdt":
			tl.tfdtBox = append([]byte(nil), data[tc.offset:tc.offset+tc.size]...)
			if ce-cs >= 8 {
				if data[cs] == 1 {
					tfdt = binary.BigEndian.Uint64(data[cs+4 : cs+12])
				} else {
					tfdt = uint64(binary.BigEndian.Uint32(data[cs+4 : cs+8]))
				}
			}
		case "trun":
			if ce-cs < 8 {
				continue
			}
			tl.trunVer = data[cs]
			tl.trunFlags = uint32(data[cs+1])<<16 | uint32(data[cs+2])<<8 | uint32(data[cs+3])
			count := binary.BigEndian.Uint32(data[cs+4 : cs+8])
			off := cs + 8
			if tl.trunFlags&0x1 != 0 && off+4 <= ce {
				dataOffset = int64(int32(binary.BigEndian.Uint32(data[off : off+4])))
				haveDataOffset = true
				off += 4
			}
			if tl.trunFlags&0x4 != 0 {
				off += 4
			}
			if haveDataOffset {
				sampleCursor = moofStart + dataOffset
			}
			var cumDur int64
			for i := uint32(0); i < count; i++ {
				sm := segSample{}
				dur := tl.defDur
				size := tl.defSize
				if tl.trunFlags&0x100 != 0 && off+4 <= ce {
					sm.durPresent = true
					sm.dur = binary.BigEndian.Uint32(data[off : off+4])
					dur = sm.dur
					off += 4
				}
				if tl.trunFlags&0x200 != 0 && off+4 <= ce {
					sm.sizePresent = true
					size = binary.BigEndian.Uint32(data[off : off+4])
					off += 4
				}
				if tl.trunFlags&0x400 != 0 && off+4 <= ce {
					sm.flagsPresent = true
					sm.flags = binary.BigEndian.Uint32(data[off : off+4])
					off += 4
				}
				var ctts int64
				if tl.trunFlags&0x800 != 0 && off+4 <= ce {
					sm.cttsPresent = true
					sm.ctts = int32(binary.BigEndian.Uint32(data[off : off+4]))
					ctts = int64(sm.ctts)
					off += 4
				}
				sm.size = size
				if presList, ok := presTicks[tl.trackID]; ok && presCounters[tl.trackID] < len(presList) {
					sm.pres = presList[presCounters[tl.trackID]]
				} else {
					sm.pres = int64(tfdt) + cumDur + ctts
				}
				presCounters[tl.trackID]++
				if sampleCursor >= 0 {
					sm.offset = sampleCursor
					sampleCursor += int64(size)
				}
				if !tl.haveFirst {
					tl.firstPres = sm.pres
					tl.haveFirst = true
				}
				tl.samples = append(tl.samples, sm)
				cumDur += int64(dur)
			}
		}
	}
	tl.tfdt = tfdt
	if ts2, ok := timescaleOf[tl.trackID]; ok {
		tl.timescale = ts2
	}
	return tl
}

// buildTrunBox renders a trun box for kept samples with the given
// data-offset (relative to enclosing moof start), preserving the
// original box's field layout.
func buildTrunBox(tl *trafLayout, kept []segSample, dataOffset int32) []byte {
	flags := tl.trunFlags
	var payload bytes.Buffer
	_ = binary.Write(&payload, binary.BigEndian,
		uint32(tl.trunVer)<<24|(flags&0xffffff))
	_ = binary.Write(&payload, binary.BigEndian, uint32(len(kept)))
	if flags&0x1 != 0 {
		_ = binary.Write(&payload, binary.BigEndian, dataOffset)
	}
	if flags&0x4 != 0 {
		var ff uint32
		if len(kept) > 0 {
			ff = kept[0].flags
		}
		_ = binary.Write(&payload, binary.BigEndian, ff)
	}
	for _, sm := range kept {
		if flags&0x100 != 0 {
			_ = binary.Write(&payload, binary.BigEndian, sm.dur)
		}
		if flags&0x200 != 0 {
			_ = binary.Write(&payload, binary.BigEndian, sm.size)
		}
		if flags&0x400 != 0 {
			_ = binary.Write(&payload, binary.BigEndian, sm.flags)
		}
		if flags&0x800 != 0 {
			_ = binary.Write(&payload, binary.BigEndian, uint32(sm.ctts))
		}
	}
	return makeBox("trun", payload.Bytes())
}

func makeBox(typ string, payload []byte) []byte {
	var buf bytes.Buffer
	_ = binary.Write(&buf, binary.BigEndian, uint32(len(payload)+8))
	buf.WriteString(typ)
	buf.Write(payload)
	return buf.Bytes()
}

// sampleTrimSegment drops samples whose presentation time is
// outside [startSec, endSec) (source timeline, less tolerance at
// the end) and rebuilds the moof/mdat layout. presTicks maps
// trackID to presentation times in track ticks (decode order,
// from ffprobe, in the segment file's own timeline); offsetSec
// translates source seconds to that file timeline (from keyframe
// alignment). Lower trimming removes demuxer pre-roll (samples
// before the window start) so the segment timeline starts
// exactly at its grid boundary.
func sampleTrimSegment(segData, initData []byte, startSec, endSec, offsetSec float64, presTicks map[uint32][]int64) ([]byte, error) {
	tracks, err := parseInitTracks(initData)
	if err != nil {
		return nil, err
	}
	timescaleOf := map[uint32]uint32{}
	for _, t := range tracks {
		timescaleOf[t.trackID] = t.timescale
	}
	type frag struct {
		mfhd  []byte
		trafs []*trafLayout
	}
	var frags []*frag
	presCounters := map[uint32]int{}
	trackFirstPres := map[uint32]int64{}
	for _, top := range scanBoxes(segData, 0, int64(len(segData))) {
		if top.typ != "moof" {
			continue
		}
		fr := &frag{}
		s, e := boxContentRange(segData, top)
		for _, child := range scanBoxes(segData, s, e) {
			switch child.typ {
			case "mfhd":
				fr.mfhd = append([]byte(nil), segData[child.offset:child.offset+child.size]...)
			case "traf":
				tl := parseTrafSamples(segData, child, top.offset, timescaleOf, presTicks, presCounters)
				fr.trafs = append(fr.trafs, tl)
				if tl.haveFirst {
					if _, ok := trackFirstPres[tl.trackID]; !ok {
						trackFirstPres[tl.trackID] = tl.firstPres
					}
				}
			}
		}
		frags = append(frags, fr)
	}
	if len(frags) == 0 {
		return nil, fmt.Errorf("no fragments found in segment")
	}
	boundsOf := func(tl *trafLayout) (lo, hi int64) {
		ts := tl.timescale
		if ts == 0 {
			ts = 16000
		}
		// Window [start, end) in file-timeline ticks: samples
		// outside are dropped, with NO end tolerance. (The former
		// 0.25s tolerance dropped the last ~8 frames of every
		// segment while the next segment starts at the grid
		// boundary, leaving a ~0.33s timestamp hole at every join
		// — visible glitch + audio stutter in the player. A rare
		// duplicated frame at a join from jitter is harmless by
		// comparison: MSE trims overlaps, holes stall.)
		lo = int64((startSec+offsetSec)*float64(ts) + 0.5)
		hiF := (endSec + offsetSec) * float64(ts)
		if hiF < 0 {
			hiF = 0
		}
		return lo, int64(hiF + 0.5)
	}
	_ = trackFirstPres
	var out bytes.Buffer
	fragIdx := 0
	changed := false
	for _, top := range scanBoxes(segData, 0, int64(len(segData))) {
		switch top.typ {
		case "moof":
			fr := frags[fragIdx]
			fragIdx++
			type keptTraf struct {
				tl      *trafLayout
				kept    []segSample
				tfdtBox []byte
			}
			var keptTrafs []keptTraf
			for _, tl := range fr.trafs {
				lo, hi := boundsOf(tl)
				var kept []segSample
				var firstDecodeOff int64
				var cumDur int64
				foundKept := false
				for _, sm := range tl.samples {
					if sm.pres >= lo && sm.pres < hi {
						if !foundKept {
							firstDecodeOff = cumDur
							foundKept = true
						}
						kept = append(kept, sm)
					}
					d := int64(tl.defDur)
					if sm.durPresent {
						d = int64(sm.dur)
					}
					cumDur += d
				}
				// Absolute-timeline tfdt: presentation in the output
				// must land on the source grid timeline, not restart
				// at the encode-relative zero. Chrome's MSE tolerates
				// per-segment restarts via timestampOffset; Firefox's
				// does not (bufferAppendNoProgress -> fatal -> remux
				// fallback with a black frame). Shift by the first
				// kept sample's decode offset minus the file-to-source
				// offsetSec translation for this track's timescale.
				tfdtBox := tl.tfdtBox
				if len(kept) > 0 && tl.tfdtBox != nil {
					ts := tl.timescale
					if ts == 0 {
						ts = 16000
					}
					delta := int64(-offsetSec*float64(ts) + 0.5)
					if offsetSec > 0 {
						delta = int64(-offsetSec*float64(ts) - 0.5)
					}
					nv := int64(tl.tfdt) + firstDecodeOff + delta
					if nv < 0 {
						nv = 0
					}
					tfdtBox = shiftedTfdtBox(tl.tfdtBox, uint64(nv))
					if !bytes.Equal(tfdtBox, tl.tfdtBox) {
						changed = true
					}
				}
				// len(kept)==0: fragment lies entirely past the
				// window end — drop the traf for this fragment
				// (buildMoof skips empty trafs).
				if len(kept) < len(tl.samples) {
					changed = true
				}
				keptTrafs = append(keptTrafs, keptTraf{tl: tl, kept: kept, tfdtBox: tfdtBox})
			}
			var mdatPayload bytes.Buffer
			for _, kt := range keptTrafs {
				for _, sm := range kt.kept {
					if sm.offset < 0 || sm.offset+int64(sm.size) > int64(len(segData)) {
						return nil, fmt.Errorf("sample data out of range (track %d)", kt.tl.trackID)
					}
					mdatPayload.Write(segData[sm.offset : sm.offset+int64(sm.size)])
				}
			}
			buildMoof := func(offsets []int32) []byte {
				var moofPayload bytes.Buffer
				if fr.mfhd != nil {
					moofPayload.Write(fr.mfhd)
				}
				for ti, kt := range keptTrafs {
					if len(kt.kept) == 0 {
						continue
					}
					var trafPayload bytes.Buffer
					trafPayload.Write(kt.tl.tfhdBox)
					if kt.tfdtBox != nil {
						trafPayload.Write(kt.tfdtBox)
					}
					trafPayload.Write(buildTrunBox(kt.tl, kt.kept, offsets[ti]))
					moofPayload.Write(makeBox("traf", trafPayload.Bytes()))
				}
				return makeBox("moof", moofPayload.Bytes())
			}
			n := len(keptTrafs)
			probe := buildMoof(make([]int32, n))
			moofSize := int64(len(probe))
			offsets := make([]int32, n)
			cursor := moofSize + 8
			for ti, kt := range keptTrafs {
				offsets[ti] = int32(cursor)
				for _, sm := range kt.kept {
					cursor += int64(sm.size)
				}
			}
			out.Write(buildMoof(offsets))
			out.Write(makeBox("mdat", mdatPayload.Bytes()))
		case "mdat":
			continue
		case "sidx", "mfra":
			changed = true
			continue
		default:
			out.Write(segData[top.offset : top.offset+top.size])
		}
	}
	if !changed {
		return segData, nil
	}
	return out.Bytes(), nil
}

// sampleTrimFile trims the segment file at path in place to the
// window [startSec, endSec) (sample-accurate; see
// sampleTrimSegment).
func sampleTrimFile(segPath, initPath string, startSec, endSec, offsetSec float64, presTicks map[uint32][]int64) error {
	initData, err := os.ReadFile(initPath)
	if err != nil {
		return err
	}
	segData, err := os.ReadFile(segPath)
	if err != nil {
		return err
	}
	trimmed, err := sampleTrimSegment(segData, initData, startSec, endSec, offsetSec, presTicks)
	if err != nil {
		return err
	}
	if len(trimmed) == len(segData) {
		return nil
	}
	tmp := segPath + ".strim"
	if err := os.WriteFile(tmp, trimmed, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, segPath)
}

// trimSegmentToWindow truncates segData at the first fragment whose
// video presentation start is at/after the first fragment's start
// plus durSec (less tolerance). Returns the truncated bytes (also
// dropping any mfra tail after the last kept fragment's mdat when
// truncation happens) and whether a boundary fragment was found.
// When no fragment starts at/after the bound (EOF segment, or the
// encode stopped short), data is returned unchanged with
// found=false so callers can retry with a larger encode bound.
func trimSegmentToWindow(segData, initData []byte, durSec, gridStartSec float64) ([]byte, bool, error) {
	tracks, err := parseInitTracks(initData)
	if err != nil {
		return nil, false, err
	}
	vt := videoTrack(tracks)
	if vt.timescale == 0 {
		return nil, false, fmt.Errorf("video track timescale unknown")
	}
	frags := fragmentStarts(segData, vt.trackID)
	if len(frags) == 0 {
		return nil, false, fmt.Errorf("no fragments found in segment")
	}
	// Tolerance: output presentation diffs trail source-grid diffs
	// by up to ~0.1-0.2s (B-frame reorder + timescale rescale,
	// measured), so a fragment starting within 0.25s before the
	// bound is treated as the boundary fragment. Worst case the
	// segment ends a few frames early; the playlist discontinuity
	// at the next segment absorbs that, whereas keeping the
	// boundary fragment overshoots by a whole segment.
	tolTicks := uint64(0.25 * float64(vt.timescale))
	durTicks := uint64(durSec*float64(vt.timescale) + 0.5)
	if durTicks > tolTicks {
		durTicks -= tolTicks
	} else {
		durTicks = 0
	}
	bound := frags[0].tfdt + durTicks
	// Shift every tfdt onto the absolute grid timeline (see
	// sampleTrimSegment): the fallback path keeps whole fragments,
	// so only the constant delta applies.
	deltaSec := gridStartSec - float64(frags[0].tfdt)/float64(vt.timescale)
	shifted := shiftAllTfdt(segData, tracks, deltaSec)
	// Keep fragments starting before the bound.
	for i, f := range frags {
		if f.tfdt+1 >= bound && i > 0 {
			return shifted[:f.offset], true, nil
		}
	}
	return shifted, false, nil
}

// trimSegmentFile trims the segment file at path in place using the
// init file's track layout. It reports whether a boundary fragment
// was found (false means the file was left unchanged).
func trimSegmentFile(segPath, initPath string, durSec, gridStartSec float64) (bool, error) {
	initData, err := os.ReadFile(initPath)
	if err != nil {
		return false, err
	}
	segData, err := os.ReadFile(segPath)
	if err != nil {
		return false, err
	}
	trimmed, found, err := trimSegmentToWindow(segData, initData, durSec, gridStartSec)
	if err != nil {
		return false, err
	}
	if len(trimmed) == len(segData) {
		return found, nil
	}
	var buf bytes.Buffer
	buf.Write(trimmed)
	tmp := segPath + ".trim"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return false, err
	}
	return found, os.Rename(tmp, segPath)
}
