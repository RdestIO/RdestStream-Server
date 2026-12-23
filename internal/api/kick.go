package api

// sourceKickPath maps a MediaMTX path-source or reader type to the API
// collection whose kick endpoint drops that session/connection.
var sourceKickPath = map[string]string{
	"rtspSession":   "rtspsessions",
	"rtspsSession":  "rtspssessions",
	"webRTCSession": "webrtcsessions",
	"rtmpConn":      "rtmpconns",
	"rtmpsConn":     "rtmpsconns",
	"srtConn":       "srtconns",
}
