package api

import (
	"time"

	"github.com/RdestIO/RdestStream-Server/internal/store"
)

// noSignalStartupGrace is how long after an authorized publish a stream that
// is not yet counted live is not "no_signal": publish auth clears the stored
// reason and sets last_publish_at before liveness first sees the path's
// counter advance.
const noSignalStartupGrace = 10 * time.Second

// stopFields derives the viewer-facing stop_reason and stop_reason_at of a
// stream at `now`. A live stream, or any stream while MediaMTX is unreachable
// (mtxOK=false), has neither. Otherwise a stored reason is reported with its
// time in UTC; a stream with no stored reason whose last publish is older than
// noSignalStartupGrace is "no_signal" timed by lastData (liveness.lastData:
// the last sample that saw its counter grow) in UTC, or with no time when
// lastData is nil or older than the last publish (a new publish that never
// went live must not show the previous session's time); a stream that never
// published, or published more recently than that, has neither.
func stopFields(online bool, st store.StopState, mtxOK bool, now time.Time, lastData *time.Time) (reason *string, at *time.Time) {
	if online || !mtxOK {
		return nil, nil
	}
	if st.Reason != nil {
		if st.ReasonAt != nil {
			t := st.ReasonAt.UTC()
			at = &t
		}
		return st.Reason, at
	}
	if st.LastPublishAt != nil && now.Sub(*st.LastPublishAt) > noSignalStartupGrace {
		r := "no_signal"
		if lastData != nil && !lastData.Before(*st.LastPublishAt) {
			t := lastData.UTC()
			at = &t
		}
		return &r, at
	}
	return nil, nil
}

// timePtr returns &t when ok and nil otherwise; it takes lastData's results
// as they are.
func timePtr(t time.Time, ok bool) *time.Time {
	if !ok {
		return nil
	}
	return &t
}
