package cue

import (
	"encoding/binary"
	"testing"
)

type flacTestIndex struct {
	offset uint64
	number byte
}

type flacTestTrack struct {
	offset  uint64
	number  byte
	isrc    string
	nonAud  bool
	indices []flacTestIndex
}

func buildFLACCueSheetBlock(isCD bool, tracks []flacTestTrack) []byte {
	buf := make([]byte, 396)
	if isCD {
		buf[136] = 0x80
	}
	buf[395] = byte(len(tracks))

	for _, tr := range tracks {
		hdr := make([]byte, 36)
		binary.BigEndian.PutUint64(hdr[0:8], tr.offset)
		hdr[8] = tr.number
		copy(hdr[9:21], tr.isrc)
		if tr.nonAud {
			hdr[21] = 0x80
		}
		hdr[35] = byte(len(tr.indices))
		buf = append(buf, hdr...)

		for _, idx := range tr.indices {
			entry := make([]byte, 12)
			binary.BigEndian.PutUint64(entry[0:8], idx.offset)
			entry[8] = idx.number
			buf = append(buf, entry...)
		}
	}
	return buf
}

func TestParseFLACCueSheetBlockIndex01AndRounding(t *testing.T) {
	const sampleRate = 44100
	const cdFrameSamples = 588

	data := buildFLACCueSheetBlock(true, []flacTestTrack{
		{
			offset: 0,
			number: 1,
			isrc:   "USRC17607839",
			indices: []flacTestIndex{
				{offset: 0, number: 1},
			},
		},
		{
			offset: 10 * sampleRate,
			number: 2,
			indices: []flacTestIndex{
				{offset: 0, number: 0},
				{offset: 2 * sampleRate, number: 1},
				{offset: 5 * sampleRate, number: 2},
			},
		},
		{
			offset: 55 * cdFrameSamples,
			number: 3,
			indices: []flacTestIndex{
				{offset: 0, number: 1},
			},
		},
		{
			offset: 30 * sampleRate,
			number: 170,
		},
	})

	sheet, err := ParseFLACCueSheetBlock(data, sampleRate)
	if err != nil {
		t.Fatalf("ParseFLACCueSheetBlock failed: %v", err)
	}
	if len(sheet.Files) != 1 || len(sheet.Files[0].Tracks) != 3 {
		t.Fatalf("expected 3 tracks, got %+v", sheet.Files)
	}

	tracks := sheet.Files[0].Tracks
	if tracks[0].Start != (CUETime{0, 0, 0}) || tracks[0].ISRC != "USRC17607839" {
		t.Errorf("track 1: got %+v", tracks[0])
	}
	if want := (CUETime{0, 12, 0}); tracks[1].Start != want {
		t.Errorf("track 2 start: got %+v, want %+v", tracks[1].Start, want)
	}
	if want := (CUETime{0, 0, 55}); tracks[2].Start != want {
		t.Errorf("track 3 start: got %+v, want %+v", tracks[2].Start, want)
	}
}

func TestParseFLACCueSheetBlockNonCDLeadOut(t *testing.T) {
	const sampleRate = 48000

	data := buildFLACCueSheetBlock(false, []flacTestTrack{
		{
			offset: 0,
			number: 1,
			indices: []flacTestIndex{
				{offset: 0, number: 1},
			},
		},
		{
			offset: 60 * sampleRate,
			number: 255,
		},
	})

	sheet, err := ParseFLACCueSheetBlock(data, sampleRate)
	if err != nil {
		t.Fatalf("ParseFLACCueSheetBlock failed: %v", err)
	}
	if len(sheet.Files) != 1 || len(sheet.Files[0].Tracks) != 1 {
		t.Fatalf("expected 1 audio track (lead-out 255 skipped), got %+v", sheet.Files)
	}
	if sheet.Files[0].Tracks[0].Number != 1 {
		t.Errorf("expected track 1, got %+v", sheet.Files[0].Tracks[0])
	}
}
