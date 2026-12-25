package services

import (
	"slices"
	"testing"
)

func TestPluginTranscodeInputAnalysis(t *testing.T) {
	for _, tc := range []struct {
		format, codec, want string
	}{
		{"mpegts", "aac", "1"},
		{"mpegts", "", "0"},
		{"mpegts", "mp3", "0"},
		{"adts", "aac", "0"},
		{"auto", "aac", ""},
		{"auto", "", ""},
	} {
		args := pluginTranscodeArgs(tc.format, tc.codec, 192)
		input := args[:slices.Index(args, "-i")]
		var got string
		if i := slices.Index(input, "-analyzeduration"); i >= 0 {
			got = input[i+1]
		}
		if got != tc.want {
			t.Errorf("format=%q codec=%q: -analyzeduration = %q, want %q", tc.format, tc.codec, got, tc.want)
		}
	}
}
