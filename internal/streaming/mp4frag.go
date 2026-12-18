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

// fragmentStarts returns, per moof fragment in segment data, its
// byte offset and the video track's presentation start (tfdt +
// first-sample composition offset, in video ticks). Fragments are
// per-keyframe, so presentation starts are keyframe PTS values —
// the domain the segment grid lives in (tfdt alone is decode time
// and trails presentation by the B-frame reorder depth).
func fragmentStarts(data []byte, videoID uint32) []struct {
	offset int64
	tfdt   uint64
} {
	var frags []struct {
		offset int64
		tfdt   uint64
	}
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
				frags = append(frags, struct {
					offset int64
					tfdt   uint64
				}{offset: top.offset, tfdt: uint64(pres)})
			}
		}
	}
	return frags
}

// trimSegmentToWindow truncates segData at the first fragment whose
// video presentation start is at/after the first fragment's start
// plus durSec (less tolerance). Returns the truncated bytes (also
// dropping any mfra tail after the last kept fragment's mdat when
// truncation happens) and whether a boundary fragment was found.
// When no fragment starts at/after the bound (EOF segment, or the
// encode stopped short), data is returned unchanged with
// found=false so callers can retry with a larger encode bound.
func trimSegmentToWindow(segData, initData []byte, durSec float64) ([]byte, bool, error) {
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
	// Keep fragments starting before the bound.
	for i, f := range frags {
		if f.tfdt+1 >= bound && i > 0 {
			return segData[:f.offset], true, nil
		}
	}
	return segData, false, nil
}

// trimSegmentFile trims the segment file at path in place using the
// init file's track layout. It reports whether a boundary fragment
// was found (false means the file was left unchanged).
func trimSegmentFile(segPath, initPath string, durSec float64) (bool, error) {
	initData, err := os.ReadFile(initPath)
	if err != nil {
		return false, err
	}
	segData, err := os.ReadFile(segPath)
	if err != nil {
		return false, err
	}
	trimmed, found, err := trimSegmentToWindow(segData, initData, durSec)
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
