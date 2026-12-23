// Package recmux assembles the MP4 file that the MediaMTX playback server
// returns from /get?format=mp4, directly from the fMP4 segments MediaMTX
// recorded into one flat directory, and serves it with random access.
//
// Segment selection, concatenation, GOP trimming and timestamps are a port of
// MediaMTX v1.21.4 (internal/recordstore and internal/playback); the MP4 is
// marshaled by the same mediacommon pmp4 version, so for the same files and
// the same start and duration the output is byte-identical. MediaMTX v1.22
// changed that code only to stop reading when the client disconnects; go.mod
// keeps mediacommon and go-mp4 at the versions the deployed MediaMTX pins
// (v1.22.1: mediacommon v2.10.1, go-mp4 v1.7.4).
//
// Build runs the muxer once without reading sample data: it keeps the
// ftyp+moov+mdat header and the position of every sample inside the segment
// files. A Reader then serves any byte range of the file from that Layout.
//
// BuildPieces and WritePiecesMP4 join an explicit list of pieces (publisher
// sessions, each one or more files) into one MP4 with the same muxer: every
// piece starts where the longest track before it ends, so the gaps between
// the sessions disappear. They refuse, with a MismatchError, files whose
// tracks the parameter policy rejects (Mismatch, also used to group the
// recordings list), broken file continuity inside a piece and pieces without
// video samples. Neither path writes an MP4 larger than 4 GiB: pmp4 would
// wrap its 32-bit offsets, so the muxer returns ErrTooLarge instead.
package recmux
