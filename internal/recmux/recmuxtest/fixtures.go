// Package recmuxtest writes synthetic MediaMTX fMP4 recording segments for
// tests of recmux and its users.
package recmuxtest

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	amp4 "github.com/abema/go-mp4"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/mpeg4audio"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/fmp4/seekablebuffer"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mp4/codecs"

	"github.com/RdestIO/RdestStream-Server/internal/recmux"
)

// Track IDs and time scales of the synthetic segments.
const (
	VideoTrackID   = 1
	AudioTrackID   = 2
	VideoTimeScale = 90000
	AudioTimeScale = 48000

	videoFPS         = 30
	videoSampleDelta = VideoTimeScale / videoFPS
	audioSampleDelta = 1024 // MPEG-4 audio frame
)

// 1920x1080 baseline, the SPS used by mediacommon's own fmp4 tests.
var testSPS = []byte{
	0x67, 0x42, 0xc0, 0x28, 0xd9, 0x00, 0x78, 0x02,
	0x27, 0xe5, 0x84, 0x00, 0x00, 0x03, 0x00, 0x04,
	0x00, 0x00, 0x03, 0x00, 0xf0, 0x3c, 0x60, 0xc9,
	0x20,
}

// AltSPS is a 1280x720 H.264 SPS (from a real MediaMTX recording), for
// segments whose video parameters differ from the default 1920x1080 one.
var AltSPS = []byte{
	0x67, 0x42, 0xc0, 0x1f, 0xda, 0x01, 0x40, 0x16,
	0xec, 0x04, 0x40, 0x00, 0x00, 0x03, 0x00, 0x40,
	0x00, 0x00, 0x07, 0xa3, 0xc6, 0x0c, 0xa8,
}

// Segment describes one recording segment: H.264 at 30 fps with a key frame
// every 30 samples, optionally MPEG-4 audio at 48 kHz, split into 1 s parts.
type Segment struct {
	// Start is the wall-clock start; it names the file.
	Start time.Time
	// Mtxi is written into moov/udta; nil writes no udta (legacy segment).
	Mtxi *recmux.Mtxi
	// Parts is the number of 1 s parts.
	Parts int
	// Audio adds the audio track.
	Audio bool
	// SPS of the video track; nil = the default 1920x1080 SPS.
	SPS []byte
	// NoVideoSamples keeps the video track in the init but writes none of
	// its samples into the parts.
	NoVideoSamples bool
	// AudioDelay is added to the base time of every audio part.
	AudioDelay time.Duration
	// VideoJitter moves the video base time of part p by p×VideoJitter
	// ticks: every part after the first starts that many ticks after the
	// end of the previous one (MediaMTX rounds each part's base time on
	// its own).
	VideoJitter int
	// Payload, when positive, is the size of every sample payload (at least
	// 13 bytes); 0 keeps the varying sizes. For large synthetic files.
	Payload int
}

// VideoSamples is the number of video samples in the segment.
func (s Segment) VideoSamples() int {
	if s.NoVideoSamples {
		return 0
	}
	return s.Parts * videoFPS
}

// AudioSamples is the number of audio samples in the segment.
func (s Segment) AudioSamples() int {
	if !s.Audio {
		return 0
	}
	return audioFirstSample(s.Parts)
}

// audioFirstSample is the index of the first audio sample whose DTS is at or
// after second p.
func audioFirstSample(p int) int {
	return (p*AudioTimeScale + audioSampleDelta - 1) / audioSampleDelta
}

// SamplePayload is the payload of sample n (0-based, counted from the start
// of the segment) of a track. It encodes the segment start, the track and the
// sample number, so every sample in a test directory is unique; sizes vary.
func SamplePayload(seg Segment, track, n int) []byte {
	var size int
	switch {
	case seg.Payload > 0:
		size = max(13, seg.Payload)
	case track == AudioTrackID:
		size = 100 + (n%5)*9
	case n%videoFPS == 0:
		size = 1500 + (n%7)*11
	default:
		size = 200 + (n%13)*17
	}
	buf := make([]byte, size)
	binary.BigEndian.PutUint64(buf[0:], uint64(seg.Start.UnixMicro()))
	buf[8] = byte(track)
	binary.BigEndian.PutUint32(buf[9:], uint32(n))
	for i := 13; i < size; i++ {
		buf[i] = byte(n*7 + track*13 + i)
	}
	return buf
}

// FileName is the MediaMTX segment file name for a start time
// (%Y-%m-%d_%H-%M-%S-%f.mp4, UTC).
func FileName(start time.Time) string {
	start = start.UTC()
	return fmt.Sprintf("%s-%06d.mp4", start.Format("2006-01-02_15-04-05"), start.Nanosecond()/1000)
}

// InitTracks returns new copies of the init tracks WriteSegment writes for
// seg: H.264 video (seg.SPS) and, with seg.Audio, MPEG-4 audio.
func InitTracks(seg Segment) []*fmp4.InitTrack {
	sps := testSPS
	if seg.SPS != nil {
		sps = seg.SPS
	}
	tracks := []*fmp4.InitTrack{{
		ID:        VideoTrackID,
		TimeScale: VideoTimeScale,
		Codec:     &codecs.H264{SPS: sps, PPS: []byte{0x08}},
	}}
	if seg.Audio {
		tracks = append(tracks, &fmp4.InitTrack{
			ID:        AudioTrackID,
			TimeScale: AudioTimeScale,
			Codec: &codecs.MPEG4Audio{
				Config: mpeg4audio.AudioSpecificConfig{
					Type:          mpeg4audio.ObjectTypeAACLC,
					SampleRate:    AudioTimeScale,
					ChannelConfig: 2,
					ChannelCount:  2,
				},
			},
		})
	}
	return tracks
}

// WriteSegment writes seg into dir (created if missing) the way the MediaMTX
// recorder does: the fmp4.Init, then one fmp4.Part per second. It returns the
// file path.
func WriteSegment(t testing.TB, dir string, seg Segment) string {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	init := fmp4.Init{Tracks: InitTracks(seg)}
	if seg.Mtxi != nil {
		m := *seg.Mtxi
		init.UserData = []amp4.IBox{&m}
	}

	var out []byte
	var buf seekablebuffer.Buffer
	if err := init.Marshal(&buf); err != nil {
		t.Fatal(err)
	}
	out = append(out, buf.Bytes()...)

	audioDelay := int64(seg.AudioDelay) * AudioTimeScale / int64(time.Second)
	for p := range seg.Parts {
		part := fmp4.Part{SequenceNumber: uint32(p)}

		if !seg.NoVideoSamples {
			video := &fmp4.PartTrack{
				ID:       VideoTrackID,
				BaseTime: uint64(p*videoFPS*videoSampleDelta + p*seg.VideoJitter),
			}
			for n := p * videoFPS; n < (p+1)*videoFPS; n++ {
				sa := &fmp4.Sample{
					Duration:        videoSampleDelta,
					IsNonSyncSample: n%videoFPS != 0,
					Payload:         SamplePayload(seg, VideoTrackID, n),
				}
				if sa.IsNonSyncSample && n%2 == 1 {
					sa.PTSOffset = videoSampleDelta / 2
				}
				video.Samples = append(video.Samples, sa)
			}
			part.Tracks = append(part.Tracks, video)
		}

		if seg.Audio {
			first, next := audioFirstSample(p), audioFirstSample(p+1)
			audio := &fmp4.PartTrack{
				ID:       AudioTrackID,
				BaseTime: uint64(int64(first*audioSampleDelta) + audioDelay),
			}
			for n := first; n < next; n++ {
				audio.Samples = append(audio.Samples, &fmp4.Sample{
					Duration: audioSampleDelta,
					Payload:  SamplePayload(seg, AudioTrackID, n),
				})
			}
			part.Tracks = append(part.Tracks, audio)
		}
		if len(part.Tracks) == 0 {
			continue
		}

		buf = seekablebuffer.Buffer{}
		if err := part.Marshal(&buf); err != nil {
			t.Fatal(err)
		}
		out = append(out, buf.Bytes()...)
	}

	fpath := filepath.Join(dir, FileName(seg.Start))
	if err := os.WriteFile(fpath, out, 0o644); err != nil {
		t.Fatal(err)
	}
	return fpath
}
