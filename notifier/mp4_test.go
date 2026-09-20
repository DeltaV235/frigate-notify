package notifier

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

// testTrack describes one track of a synthetic clip
type testTrack struct {
	id        uint32
	timescale uint32
	starts    []uint64   // fragment base times, as a broken camera would write them
	samples   [][]uint32 // sample durations per fragment
	// delay is an empty edit, which is what a track whose timestamps lead the
	// rest of the file ends up with
	delay uint64
}

func testU32(value uint32) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, value)
	return out
}

func testU64(value uint64) []byte {
	out := make([]byte, 8)
	binary.BigEndian.PutUint64(out, value)
	return out
}

func testJoin(parts ...[]byte) []byte {
	var out []byte
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func testBox(typ string, body []byte) []byte {
	out := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(8+len(body)))
	copy(out[4:8], typ)
	return append(out, body...)
}

// buildTestClip writes a fragmented MP4 shaped like the ones Frigate produces
func buildTestClip(tracks []testTrack) []byte {
	var traks [][]byte
	var trex [][]byte

	for _, track := range tracks {
		tkhd := testBox("tkhd", testJoin(
			[]byte{0, 0, 0, 3},     // version 0, flags enabled|in movie
			testU32(0), testU32(0), // creation, modification
			testU32(track.id),
			testU32(0), testU32(0), // reserved, duration
			make([]byte, 60), // the rest of the header, unused here
		))
		mdhd := testBox("mdhd", testJoin(
			[]byte{0, 0, 0, 0},
			testU32(0), testU32(0),
			testU32(track.timescale),
			testU32(0), // duration, left at zero by an empty moov
			make([]byte, 4),
		))
		var edts []byte
		if track.delay > 0 {
			edts = testBox("edts", testBox("elst", testJoin(
				[]byte{0, 0, 0, 0},
				testU32(2),
				// an empty edit, delaying the track before its samples start
				testU32(uint32(track.delay)), testU32(0xFFFFFFFF), testU32(1<<16),
				// the track's own samples
				testU32(1000), testU32(0), testU32(1<<16),
			)))
		}
		traks = append(traks, testBox("trak", testJoin(
			tkhd,
			edts,
			testBox("mdia", testJoin(
				mdhd,
				testBox("minf", testBox("stbl", testBox("stsd", []byte{0, 0, 0, 0, 0, 0, 0, 0}))),
			)),
		)))
		trex = append(trex, testBox("trex", testJoin(
			[]byte{0, 0, 0, 0},
			testU32(track.id), testU32(1), testU32(0), testU32(0), testU32(0),
		)))
	}

	mvhd := testBox("mvhd", testJoin(
		[]byte{0, 0, 0, 0},
		testU32(0), testU32(0),
		testU32(1000), testU32(0),
		make([]byte, 80),
	))

	parts := [][]byte{
		testBox("ftyp", []byte("isom\x00\x00\x02\x00isomiso2mp41")),
		testBox("moov", testJoin(testJoin(testJoin(testJoin(mvhd), testJoin(traks...)), testBox("mvex", testJoin(trex...))))),
	}

	// one moof/mdat pair per fragment, interleaving the tracks the way a muxer
	// writing live fragments does
	fragments := 0
	for _, track := range tracks {
		if len(track.samples) > fragments {
			fragments = len(track.samples)
		}
	}
	for index := 0; index < fragments; index++ {
		var trafs [][]byte
		sampleCount := 0
		for _, track := range tracks {
			if index >= len(track.samples) {
				continue
			}
			durations := track.samples[index]
			sampleCount += len(durations)

			trun := testJoin([]byte{0, 0, 0x03, 0x01}, testU32(uint32(len(durations))), testU32(0))
			for _, duration := range durations {
				trun = testJoin(trun, testU32(duration), testU32(4))
			}
			trafs = append(trafs, testBox("traf", testJoin(
				testBox("tfhd", testJoin([]byte{0, 0x02, 0, 0}, testU32(track.id))),
				testBox("tfdt", testJoin([]byte{1, 0, 0, 0}, testU64(track.starts[index]))),
				testBox("trun", trun),
			)))
		}
		moof := testBox("moof", testJoin(
			testBox("mfhd", testJoin([]byte{0, 0, 0, 0}, testU32(uint32(index+1)))),
			testJoin(trafs...),
		))
		parts = append(parts, moof, testBox("mdat", make([]byte, 4*sampleCount)))
	}
	return testJoin(parts...)
}

// clipTrackSeconds reports how long a track claims to last, read back from the
// buffer rather than from any state the rewrite kept
func clipTrackSeconds(t *testing.T, data []byte, id uint32) float64 {
	t.Helper()
	moov, moofs, ok := mp4Layout(data)
	if !ok {
		t.Fatalf("clip has no moov")
	}
	tracks, ok := mp4ReadTracks(data, moov, moofs)
	if !ok {
		t.Fatalf("clip tracks are unreadable")
	}
	for _, track := range tracks {
		if track.id != id {
			continue
		}
		var total uint64
		for _, fragment := range track.fragments {
			for _, offset := range fragment.samples {
				total += uint64(binary.BigEndian.Uint32(data[offset : offset+4]))
			}
		}
		return float64(total) / float64(track.timescale)
	}
	t.Fatalf("track %d not found", id)
	return 0
}

// clipFragmentStarts reports the base time of every fragment of a track
func clipFragmentStarts(t *testing.T, data []byte, id uint32) []uint64 {
	t.Helper()
	moov, moofs, ok := mp4Layout(data)
	if !ok {
		t.Fatalf("clip has no moov")
	}
	tracks, ok := mp4ReadTracks(data, moov, moofs)
	if !ok {
		t.Fatalf("clip tracks are unreadable")
	}
	var starts []uint64
	for _, track := range tracks {
		if track.id != id {
			continue
		}
		for _, fragment := range track.fragments {
			if fragment.tfdt64 {
				starts = append(starts, binary.BigEndian.Uint64(data[fragment.tfdtOffset:fragment.tfdtOffset+8]))
			} else {
				starts = append(starts, uint64(binary.BigEndian.Uint32(data[fragment.tfdtOffset:fragment.tfdtOffset+4])))
			}
		}
	}
	return starts
}

func TestNormalizeClipTimelineRebasesFragments(t *testing.T) {
	clip := buildTestClip([]testTrack{{
		id:        1,
		timescale: 1000,
		// the second fragment sits hours after the first one ended
		starts:  []uint64{0, 22_861_000},
		samples: [][]uint32{{500, 500}, {500, 500}},
	}})

	fixed := normalizeClipTimeline(clip, 2)

	if got := clipFragmentStarts(t, fixed, 1); !bytes.Equal(testU64Slice(got), testU64Slice([]uint64{0, 1000})) {
		t.Fatalf("fragment start times = %v, want [0 1000]", got)
	}
	if got := clipTrackSeconds(t, fixed, 1); math.Abs(got-2) > 0.001 {
		t.Fatalf("duration = %v, want 2", got)
	}
}

func TestNormalizeClipTimelineClampsGaps(t *testing.T) {
	clip := buildTestClip([]testTrack{{
		id:        1,
		timescale: 1000,
		starts:    []uint64{0, 500, 2_000_000},
		samples:   [][]uint32{{500, 500}, {500, 500, 2_000_000}, {500}},
	}})

	fixed := normalizeClipTimeline(clip, 0)

	// the outlier is replaced by the value the rest of the track uses
	if got := clipTrackSeconds(t, fixed, 1); math.Abs(got-3) > 0.001 {
		t.Fatalf("duration = %v, want 3", got)
	}
	if got := clipFragmentStarts(t, fixed, 1); !bytes.Equal(testU64Slice(got), testU64Slice([]uint64{0, 1000, 2500})) {
		t.Fatalf("fragment start times = %v, want [0 1000 2500]", got)
	}
}

func TestNormalizeClipTimelineScalesStretchedTimeline(t *testing.T) {
	// ten seconds of samples, but the timeline claims a hundred
	samples := make([]uint32, 100)
	for i := range samples {
		samples[i] = 1000
	}
	clip := buildTestClip([]testTrack{{
		id:        1,
		timescale: 1000,
		starts:    []uint64{0},
		samples:   [][]uint32{samples},
	}})

	fixed := normalizeClipTimeline(clip, 10)

	if got := clipTrackSeconds(t, fixed, 1); math.Abs(got-10) > 0.05 {
		t.Fatalf("duration = %v, want 10", got)
	}
}

func TestNormalizeClipTimelineKeepsShortTimeline(t *testing.T) {
	// only five seconds were recorded for a ten second window: that is the
	// recording being short, not the timeline being stretched
	clip := buildTestClip([]testTrack{{
		id:        1,
		timescale: 1000,
		starts:    []uint64{0},
		samples:   [][]uint32{{1000, 1000, 1000, 1000, 1000}},
	}})

	fixed := normalizeClipTimeline(clip, 10)

	if got := clipTrackSeconds(t, fixed, 1); math.Abs(got-5) > 0.001 {
		t.Fatalf("duration = %v, want 5", got)
	}
}

func TestNormalizeClipTimelineDropsEmptyEdit(t *testing.T) {
	clip := buildTestClip([]testTrack{{
		id:        2,
		timescale: 8000,
		starts:    []uint64{0},
		samples:   [][]uint32{{8000, 8000}},
		delay:     22_612_000, // hours of empty edit before the audio starts
	}})

	fixed := normalizeClipTimeline(clip, 2)

	// the audio now starts with the rest of the file
	if got := clipTrackSeconds(t, fixed, 2); math.Abs(got-2) > 0.001 {
		t.Fatalf("duration = %v, want 2", got)
	}
	elst, found := findTestBox(fixed, "elst")
	if !found {
		t.Fatalf("elst box disappeared")
	}
	if count := binary.BigEndian.Uint32(fixed[elst.body+4 : elst.body+8]); count != 1 {
		t.Fatalf("edit list has %d entries, want the empty edit dropped", count)
	}
	if mediaTime := int32(binary.BigEndian.Uint32(fixed[elst.body+12 : elst.body+16])); mediaTime < 0 {
		t.Fatalf("the remaining edit still delays the track")
	}
}

func TestNormalizeClipTimelineLeavesTracksAloneIndividually(t *testing.T) {
	clip := buildTestClip([]testTrack{
		{id: 1, timescale: 1000, starts: []uint64{0, 1000}, samples: [][]uint32{{500, 500}, {500, 500}}},
		{id: 2, timescale: 8000, starts: []uint64{0, 19_984_000}, samples: [][]uint32{{4000, 4000}, {4000, 4000}}},
	})

	fixed := normalizeClipTimeline(clip, 2)

	// both tracks last two seconds, and the broken one starts at zero like the other
	// (one second into the second fragment, in each track's own timescale)
	for id, want := range map[uint32][]uint64{1: {0, 1000}, 2: {0, 8000}} {
		starts := clipFragmentStarts(t, fixed, id)
		if !bytes.Equal(testU64Slice(starts), testU64Slice(want)) {
			t.Fatalf("track %d fragment start times = %v, want %v", id, starts, want)
		}
		if got := clipTrackSeconds(t, fixed, id); math.Abs(got-2) > 0.001 {
			t.Fatalf("track %d duration = %v, want 2", id, got)
		}
	}
}

func TestNormalizeClipTimelineIgnoresProgressiveMP4(t *testing.T) {
	clip := testJoin(
		testBox("ftyp", []byte("isom\x00\x00\x02\x00isomiso2mp41")),
		testBox("moov", testBox("mvhd", make([]byte, 100))),
		testBox("mdat", make([]byte, 64)),
	)

	if fixed := normalizeClipTimeline(clip, 10); !bytes.Equal(fixed, clip) {
		t.Fatalf("a clip without fragments was rewritten")
	}
}

func TestNormalizeClipTimelineIgnoresMalformedInput(t *testing.T) {
	for name, clip := range map[string][]byte{
		"empty":     {},
		"garbage":   bytes.Repeat([]byte{0xFF}, 64),
		"truncated": {0, 0, 0, 32, 'm', 'o', 'o', 'f'},
	} {
		if fixed := normalizeClipTimeline(clip, 10); !bytes.Equal(fixed, clip) {
			t.Fatalf("%s input was rewritten", name)
		}
	}
}

func testU64Slice(values []uint64) []byte {
	var out []byte
	for _, value := range values {
		out = append(out, testU64(value)...)
	}
	return out
}

// findTestBox returns the first box of the requested type, at any depth
func findTestBox(data []byte, typ string) (mp4Box, bool) {
	var search func([]mp4Box) (mp4Box, bool)
	search = func(boxes []mp4Box) (mp4Box, bool) {
		for _, box := range boxes {
			if box.typ == typ {
				return box, true
			}
			if found, ok := search(mp4Children(data, box)); ok {
				return found, true
			}
		}
		return mp4Box{}, false
	}
	return search(mp4Boxes(data, 0, len(data)))
}
