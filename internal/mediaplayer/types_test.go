package mediaplayer

import (
	"slices"
	"testing"
)

func TestMediaPlayerLiveCapabilitiesAgreeWithControl(t *testing.T) {
	capabilities := []string{"pause", "seek", "play_at", "get_queue"}
	state := State{Available: true, Capabilities: capabilities, Media: &Media{IsLive: true}}
	live := state.normalized()
	if !slices.Equal(live.Capabilities, []string{"pause"}) {
		t.Fatalf("live stream without a queue advertised invalid actions: %v", live.Capabilities)
	}
	position := 12.5
	seek := Action{Action: "seek", Position: &position}
	if live.checkAction(seek) != ErrConflict {
		t.Fatal("live stream accepted seek")
	}
	state.Media = &Media{SongID: 5}
	track := state.normalized()
	if !slices.Equal(track.Capabilities, []string{"pause", "seek"}) || track.checkAction(seek) != nil {
		t.Fatal("changing to a track must restore seek without mutating the provider's capabilities")
	}
}
