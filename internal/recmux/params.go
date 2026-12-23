package recmux

import (
	"fmt"
	"reflect"

	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
)

// ParamPolicy is how far the codec parameters of a later init may differ
// from the head init for their samples to go into one MP4. At every level
// the tracks must match in number, order, IDs, time scales and codec types.
type ParamPolicy int

const (
	// ParamsIdentical: the codec parameters of every track are equal (SPS,
	// PPS, VPS, AV1 sequence header, AAC config, Opus channel count, ...).
	ParamsIdentical ParamPolicy = iota
	// ParamsSameCodec: the parameters of video tracks may differ; those of
	// the other tracks are equal.
	ParamsSameCodec
)

// Mismatch returns why tracks cannot continue head under policy, or "" when
// they can. The recordings list and the muxer both decide with it.
func Mismatch(policy ParamPolicy, head, tracks []*fmp4.InitTrack) string {
	if len(tracks) != len(head) {
		return fmt.Sprintf("%d tracks, head has %d", len(tracks), len(head))
	}
	for i, h := range head {
		t := tracks[i]
		switch {
		case t.ID != h.ID:
			return fmt.Sprintf("track %d has ID %d, head %d", i+1, t.ID, h.ID)
		case t.TimeScale != h.TimeScale:
			return fmt.Sprintf("track %d time scale %d, head %d", h.ID, t.TimeScale, h.TimeScale)
		case reflect.TypeOf(t.Codec) != reflect.TypeOf(h.Codec):
			return fmt.Sprintf("track %d codec %T, head %T", h.ID, t.Codec, h.Codec)
		}
		if policy == ParamsSameCodec && h.Codec != nil && h.Codec.IsVideo() {
			continue
		}
		if !reflect.DeepEqual(t.Codec, h.Codec) {
			return fmt.Sprintf("track %d %T parameters differ from the head's", h.ID, h.Codec)
		}
	}
	return ""
}
