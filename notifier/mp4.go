package notifier

import (
	"encoding/binary"
	"slices"
)

// Frigate exports clips as fragmented MP4s (-movflags frag_keyframe+empty_moov),
// copying timestamps straight from the camera stream. A camera with an unreliable
// clock therefore produces clips whose timeline does not match the recording: a
// track can start hours into the file, fragments can be separated by huge gaps,
// or every frame can be stamped with a duration longer than it really had.
//
// Players take a video's length from that timeline, so a clip covering 18 seconds
// can open showing 6:19:22 and play in slow motion. Feishu reports the duration
// passed at upload time instead, which is why the two disagree.
//
// normalizeClipTimeline rewrites the fragment timeline so that
//
//   - every track starts at zero and runs without gaps,
//   - sample durations far above the track's normal value are clamped back to it,
//   - empty edits are dropped, so a track no longer starts with a delay,
//   - a timeline longer than the recording window is scaled down to match it.
//
// A timeline shorter than the window is left alone: that means the recording
// itself was short, and stretching it would only introduce the slow motion this
// is meant to remove.
//
// Anything which cannot be parsed is returned unchanged, so a clip is never lost
// to a malformed header, and progressive MP4s (which carry real sample tables)
// are left untouched.
const (
	// Sample durations this many times the track's median are treated as a gap
	// which was never filled by the source recording.
	mp4GapFactor = 4

	// A timeline at most this much longer than the recording window is accepted
	// as keyframe alignment and left alone.
	mp4StretchTolerance = 1.1
)

// mp4Box is one box of the file, with offsets into the buffer it was read from
type mp4Box struct {
	typ   string
	start int // first byte of the box, including its header
	body  int // first byte after the header
	end   int // first byte after the box
}

// mp4Fragment is one moof belonging to a track
type mp4Fragment struct {
	tfdtOffset int
	tfdt64     bool
	// samples holds the offset of each sample duration inside its trun
	samples  []int
	count    int    // samples in the fragment, used when durations are implicit
	duration uint32 // tfhd/trex default_sample_duration
	total    uint64 // duration of the fragment, filled in while walking
}

// mp4Track collects everything which has to be rewritten for one track
type mp4Track struct {
	id uint32
	// timescale is patched in place when the timeline has to be scaled
	timescaleOffset int
	timescale       uint32
	fragments       []mp4Fragment
	// duration patches, expressed in the movie timescale
	tkhdDurationOffset int
	tkhdDuration64     bool
	elst               mp4Box
}

// normalizeClipTimeline repairs the timeline of a clip downloaded from Frigate.
// windowSeconds is the time range the clip was requested for, or 0 when it is
// unknown - in which case the timeline is only made contiguous, not rescaled.
func normalizeClipTimeline(data []byte, windowSeconds float64) []byte {
	moov, moofs, ok := mp4Layout(data)
	if !ok || len(moofs) == 0 {
		// Not a fragmented MP4 - nothing here was generated from a live stream
		return data
	}

	tracks, ok := mp4ReadTracks(data, moov, moofs)
	if !ok || len(tracks) == 0 {
		return data
	}

	// A copy is patched rather than the caller's slice, so a failure part way
	// through cannot leave a half-rewritten clip behind
	output := make([]byte, len(data))
	copy(output, data)

	if !mp4RewriteTimeline(output, tracks, windowSeconds) {
		return data
	}
	return output
}

// mp4Layout returns the moov and the moofs of a fragmented MP4
func mp4Layout(data []byte) (mp4Box, []mp4Box, bool) {
	var moov mp4Box
	var moofs []mp4Box
	for _, box := range mp4Boxes(data, 0, len(data)) {
		switch box.typ {
		case "moov":
			moov = box
		case "moof":
			moofs = append(moofs, box)
		}
	}
	return moov, moofs, moov.end > 0
}

// mp4Boxes lists the boxes between two offsets. A box which does not fit is
// treated as the end of the list, so a truncated file still yields what it has.
func mp4Boxes(data []byte, start int, end int) []mp4Box {
	var boxes []mp4Box
	for pos := start; pos+8 <= end; {
		size := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		header := 8
		switch size {
		case 0:
			size = end - pos
		case 1:
			if pos+16 > end {
				return boxes
			}
			size64 := binary.BigEndian.Uint64(data[pos+8 : pos+16])
			if size64 > uint64(end-pos) || size64 < 16 {
				return boxes
			}
			size = int(size64)
			header = 16
		}
		if size < header || pos+size > end {
			return boxes
		}
		boxes = append(boxes, mp4Box{
			typ:   string(data[pos+4 : pos+8]),
			start: pos,
			body:  pos + header,
			end:   pos + size,
		})
		pos += size
	}
	return boxes
}

// mp4Children lists the boxes directly inside a parent box
func mp4Children(data []byte, parent mp4Box) []mp4Box {
	return mp4Boxes(data, parent.body, parent.end)
}

// mp4ReadTracks walks the moov for the tracks it declares, then walks the
// fragments to collect, per track, the timestamps which may need rewriting.
func mp4ReadTracks(data []byte, moov mp4Box, moofs []mp4Box) ([]mp4Track, bool) {
	var tracks []mp4Track
	byID := map[uint32]int{}

	for _, trak := range mp4Children(data, moov) {
		if trak.typ != "trak" {
			continue
		}
		track, ok := mp4ReadTrak(data, trak)
		if !ok {
			return nil, false
		}
		if _, seen := byID[track.id]; seen {
			// Track ids are unique in a well formed file; anything else is
			// not worth guessing about
			return nil, false
		}
		byID[track.id] = len(tracks)
		tracks = append(tracks, track)
	}
	if len(tracks) == 0 {
		return nil, false
	}

	// Defaults from mvex, used when a fragment carries no per-sample durations
	defaults := map[uint32]uint32{}
	for _, box := range mp4Children(data, moov) {
		if box.typ != "mvex" {
			continue
		}
		for _, trex := range mp4Children(data, box) {
			if trex.typ != "trex" || trex.body+20 > trex.end {
				continue
			}
			defaults[binary.BigEndian.Uint32(data[trex.body+4:trex.body+8])] =
				binary.BigEndian.Uint32(data[trex.body+16 : trex.body+20])
		}
	}

	for _, moof := range moofs {
		for _, traf := range mp4Children(data, moof) {
			if traf.typ != "traf" {
				continue
			}
			fragment, id, ok := mp4ReadTraf(data, traf)
			if !ok {
				continue
			}
			index, known := byID[id]
			if !known {
				continue
			}
			if fragment.duration == 0 {
				fragment.duration = defaults[id]
			}
			tracks[index].fragments = append(tracks[index].fragments, fragment)
		}
	}
	return tracks, true
}

// mp4ReadTrak extracts the track id, the timescale, and the places which have to
// be patched when the timeline is rewritten.
func mp4ReadTrak(data []byte, trak mp4Box) (mp4Track, bool) {
	track := mp4Track{timescaleOffset: -1}

	for _, box := range mp4Children(data, trak) {
		switch box.typ {
		case "tkhd":
			if box.body+4 > box.end {
				return track, false
			}
			// version 1 widens the timestamps, which shifts everything after them
			idOffset, durationOffset := box.body+12, box.body+20
			if data[box.body] == 1 {
				idOffset, durationOffset = box.body+20, box.body+28
				track.tkhdDuration64 = true
			}
			width := 4
			if track.tkhdDuration64 {
				width = 8
			}
			if idOffset+4 > box.end || durationOffset+width > box.end {
				return track, false
			}
			track.id = binary.BigEndian.Uint32(data[idOffset : idOffset+4])
			track.tkhdDurationOffset = durationOffset
		case "edts":
			for _, edts := range mp4Children(data, box) {
				if edts.typ == "elst" {
					track.elst = edts
				}
			}
		case "mdia":
			for _, mdia := range mp4Children(data, box) {
				if mdia.typ != "mdhd" || mdia.body+4 > mdia.end {
					continue
				}
				version := data[mdia.body]
				offset := mdia.body + 4 + 8
				if version == 1 {
					offset = mdia.body + 4 + 16
				}
				if offset+4 > mdia.end {
					return track, false
				}
				track.timescaleOffset = offset
				track.timescale = binary.BigEndian.Uint32(data[offset : offset+4])
			}
		}
	}
	if track.id == 0 || track.timescale == 0 || track.timescaleOffset < 0 {
		return track, false
	}
	return track, true
}

// mp4ReadTraf collects a fragment's base time and the sample durations it carries
func mp4ReadTraf(data []byte, traf mp4Box) (mp4Fragment, uint32, bool) {
	var fragment mp4Fragment
	var id uint32
	ok := false

	for _, box := range mp4Children(data, traf) {
		switch box.typ {
		case "tfhd":
			if box.body+8 > box.end {
				return fragment, 0, false
			}
			flags := binary.BigEndian.Uint32(data[box.body:box.body+4]) & 0xFFFFFF
			id = binary.BigEndian.Uint32(data[box.body+4 : box.body+8])
			offset := box.body + 8
			if flags&0x000001 != 0 {
				offset += 8
			}
			if flags&0x000002 != 0 {
				offset += 4
			}
			if flags&0x000008 != 0 && offset+4 <= box.end {
				fragment.duration = binary.BigEndian.Uint32(data[offset : offset+4])
			}
			ok = true
		case "tfdt":
			if box.body+8 > box.end {
				return fragment, 0, false
			}
			fragment.tfdt64 = data[box.body] == 1
			fragment.tfdtOffset = box.body + 4
			if fragment.tfdt64 && fragment.tfdtOffset+8 > box.end {
				return fragment, 0, false
			}
			if !fragment.tfdt64 && fragment.tfdtOffset+4 > box.end {
				return fragment, 0, false
			}
		case "trun":
			if box.body+8 > box.end {
				return fragment, 0, false
			}
			flags := binary.BigEndian.Uint32(data[box.body:box.body+4]) & 0xFFFFFF
			count := int(binary.BigEndian.Uint32(data[box.body+4 : box.body+8]))
			fragment.count += count
			if flags&0x000100 == 0 {
				// No per-sample durations, so the fragment's duration comes from
				// the default this fragment (or the trex) declares
				continue
			}
			offset := box.body + 8
			if flags&0x000001 != 0 {
				offset += 4
			}
			if flags&0x000004 != 0 {
				offset += 4
			}
			stride := 4
			if flags&0x000200 != 0 {
				stride += 4
			}
			if flags&0x000400 != 0 {
				stride += 4
			}
			if flags&0x000800 != 0 {
				stride += 4
			}
			for i := 0; i < count; i++ {
				if offset+4 > box.end {
					return fragment, 0, false
				}
				fragment.samples = append(fragment.samples, offset)
				offset += stride
			}
		}
	}
	if !ok || fragment.tfdtOffset == 0 {
		return fragment, 0, false
	}
	return fragment, id, true
}

// mp4RewriteTimeline patches the buffer in place. It reports false, without any
// promise about the contents, when a track does not look like it can be repaired.
func mp4RewriteTimeline(data []byte, tracks []mp4Track, windowSeconds float64) bool {
	for i := range tracks {
		track := &tracks[i]
		if len(track.fragments) == 0 {
			continue
		}

		if !mp4ClampSamples(data, track) {
			return false
		}

		// Lay the fragments out back to back, so nothing is separated by the
		// gaps a broken camera clock left behind
		var running uint64
		for j := range track.fragments {
			fragment := &track.fragments[j]
			var total uint64
			if len(fragment.samples) > 0 {
				for _, offset := range fragment.samples {
					total += uint64(binary.BigEndian.Uint32(data[offset : offset+4]))
				}
			} else {
				total = uint64(fragment.duration) * uint64(fragment.count)
			}
			fragment.total = total
			if !mp4WriteTime(data, fragment.tfdtOffset, fragment.tfdt64, running) {
				return false
			}
			running += total
		}

		if running == 0 {
			return false
		}

		// Scale a timeline which runs longer than the recording it was cut from.
		// The timescale carries the correction, so no sample has to be touched.
		timescale := uint64(track.timescale)
		seconds := float64(running) / float64(timescale)
		if windowSeconds > 0 && seconds > windowSeconds*mp4StretchTolerance {
			scaled := uint64(float64(running)/windowSeconds + 0.5)
			if scaled == 0 || scaled > 1<<31-1 {
				return false
			}
			timescale = scaled
			seconds = float64(running) / float64(timescale)
			binary.BigEndian.PutUint32(data[track.timescaleOffset:track.timescaleOffset+4], uint32(timescale))
		}

		if !mp4DropEmptyEdits(data, track) {
			return false
		}
		if track.tkhdDurationOffset > 0 {
			// The track header states a duration in the movie timescale
			movieScale := float64(mp4MovieTimescale(data))
			value := uint64(seconds*movieScale + 0.5)
			if !mp4WriteTime(data, track.tkhdDurationOffset, track.tkhdDuration64, value) {
				return false
			}
		}
	}
	return true
}

// mp4ClampSamples replaces durations which are far above the track's usual value,
// which is how a gap between fragments shows up once the file has been written.
// It reports false when there is no normal value to clamp towards.
func mp4ClampSamples(data []byte, track *mp4Track) bool {
	var all []uint32
	for _, fragment := range track.fragments {
		for _, offset := range fragment.samples {
			all = append(all, binary.BigEndian.Uint32(data[offset:offset+4]))
		}
	}
	if len(all) == 0 {
		return true
	}
	sorted := slices.Clone(all)
	slices.Sort(sorted)
	median := sorted[len(sorted)/2]
	if median == 0 {
		// Every sample claims to last no time at all, so there is no normal
		// value to clamp towards
		return false
	}
	limit := uint64(median) * mp4GapFactor
	for _, fragment := range track.fragments {
		for _, offset := range fragment.samples {
			if value := binary.BigEndian.Uint32(data[offset : offset+4]); uint64(value) > limit {
				binary.BigEndian.PutUint32(data[offset:offset+4], median)
			}
		}
	}
	return true
}

// mp4DropEmptyEdits removes edits which delay the start of a track, which is what
// a camera whose audio timestamps lead its video produces.
func mp4DropEmptyEdits(data []byte, track *mp4Track) bool {
	if track.elst.end == 0 || track.elst.body+8 > track.elst.end {
		return true
	}
	version := data[track.elst.body]
	entries := int(binary.BigEndian.Uint32(data[track.elst.body+4 : track.elst.body+8]))
	entrySize := 12
	if version == 1 {
		entrySize = 20
	}
	if entries < 0 || track.elst.body+8+entries*entrySize > track.elst.end {
		return false
	}

	kept := 0
	for i := 0; i < entries; i++ {
		from := track.elst.body + 8 + i*entrySize
		var mediaTime int64
		if version == 1 {
			mediaTime = int64(binary.BigEndian.Uint64(data[from+8 : from+16]))
		} else {
			mediaTime = int64(int32(binary.BigEndian.Uint32(data[from+4 : from+8])))
		}
		if mediaTime < 0 {
			continue
		}
		if kept != i {
			to := track.elst.body + 8 + kept*entrySize
			copy(data[to:to+entrySize], data[from:from+entrySize])
		}
		kept++
	}
	if kept == entries {
		return true
	}
	binary.BigEndian.PutUint32(data[track.elst.body+4:track.elst.body+8], uint32(kept))
	// The entries which were dropped leave a tail behind. Muxers read the count,
	// so the leftovers are only zeroed to keep the file tidy.
	for i := track.elst.body + 8 + kept*entrySize; i < track.elst.body+8+entries*entrySize; i++ {
		data[i] = 0
	}
	return true
}

// mp4MovieTimescale returns the mvhd timescale, which track durations use
func mp4MovieTimescale(data []byte) uint32 {
	for _, box := range mp4Boxes(data, 0, len(data)) {
		if box.typ != "moov" {
			continue
		}
		for _, child := range mp4Children(data, box) {
			if child.typ != "mvhd" || child.body+4 > child.end {
				continue
			}
			offset := child.body + 4 + 8
			if data[child.body] == 1 {
				offset = child.body + 4 + 16
			}
			if offset+4 <= child.end {
				return binary.BigEndian.Uint32(data[offset : offset+4])
			}
		}
	}
	return 1000
}

// mp4WriteTime writes a version 0 or version 1 MP4 time, keeping the value
// within what the field can hold
func mp4WriteTime(data []byte, offset int, wide bool, value uint64) bool {
	if wide {
		if offset+8 > len(data) {
			return false
		}
		binary.BigEndian.PutUint64(data[offset:offset+8], value)
		return true
	}
	if offset+4 > len(data) || value > 1<<32-1 {
		return false
	}
	binary.BigEndian.PutUint32(data[offset:offset+4], uint32(value))
	return true
}
