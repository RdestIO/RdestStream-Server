package recmux_test

import (
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
	"github.com/RdestIO/RdestStream-Server/internal/recmux/recmuxtest"
)

func TestMismatch(t *testing.T) {
	head := recmuxtest.InitTracks(recmuxtest.Segment{Audio: true})
	withAudio := func(edit func([]*fmp4.InitTrack)) []*fmp4.InitTrack {
		tracks := recmuxtest.InitTracks(recmuxtest.Segment{Audio: true})
		edit(tracks)
		return tracks
	}

	for _, tc := range []struct {
		name               string
		tracks             []*fmp4.InitTrack
		identical, sameCod bool // joinable at each level
	}{
		{"identical tracks", recmuxtest.InitTracks(recmuxtest.Segment{Audio: true}), true, true},
		{"SPS differs", recmuxtest.InitTracks(recmuxtest.Segment{Audio: true, SPS: recmuxtest.AltSPS}), false, true},
		{"PPS differs", withAudio(func(tr []*fmp4.InitTrack) {
			tr[0].Codec = &codecs.H264{SPS: tr[0].Codec.(*codecs.H264).SPS, PPS: []byte{0x09}}
		}), false, true},
		{"audio track missing", recmuxtest.InitTracks(recmuxtest.Segment{}), false, false},
		{"AAC config differs", withAudio(func(tr []*fmp4.InitTrack) {
			tr[1].Codec = &codecs.MPEG4Audio{Config: mpeg4audio.AudioSpecificConfig{
				Type: mpeg4audio.ObjectTypeAACLC, SampleRate: recmuxtest.AudioTimeScale, ChannelConfig: 1, ChannelCount: 1,
			}}
		}), false, false},
		{"time scale differs", withAudio(func(tr []*fmp4.InitTrack) { tr[0].TimeScale = 60000 }), false, false},
		{"track IDs swapped", withAudio(func(tr []*fmp4.InitTrack) { tr[0].ID, tr[1].ID = tr[1].ID, tr[0].ID }), false, false},
		{"video codec type differs", withAudio(func(tr []*fmp4.InitTrack) {
			tr[0].Codec = &codecs.H265{SPS: []byte{0x42}, PPS: []byte{0x44}, VPS: []byte{0x40}}
		}), false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recmux.Mismatch(recmux.ParamsIdentical, head, tc.tracks); (got == "") != tc.identical {
				t.Errorf("ParamsIdentical: Mismatch = %q, joinable want %v", got, tc.identical)
			}
			if got := recmux.Mismatch(recmux.ParamsSameCodec, head, tc.tracks); (got == "") != tc.sameCod {
				t.Errorf("ParamsSameCodec: Mismatch = %q, joinable want %v", got, tc.sameCod)
			}
		})
	}

	var zero recmux.ParamPolicy
	if zero != recmux.ParamsIdentical {
		t.Fatal("the zero ParamPolicy is not ParamsIdentical")
	}
}
