// Media-flow watchdog for WHEP playback.
//
// The WebRTC connection can stay `connected` (ICE never drops) while the
// publisher has actually stopped, leaving the <video> frozen on the last
// frame. Relying on ICE state means a ~10 s wait for the disconnect grace
// period. Instead we sample decode/playback progress directly and declare a
// STALL in ~3 s so the caller can tear down and redial a FRESH peer
// connection.
//
// We sample BOTH video and audio progress: a static screen legitimately sends
// video only at the keyframe cadence (~2 s gaps), so video-only sampling would
// falsely flag a live stream as stalled and flap the viewer offline/online.
// Audio RTP flows continuously while the publisher is alive, so it keeps the
// stall clock honest; a real stop halts both and is still caught in ~3 s.
//
// The pure functions below (initStallTracker / trackProgress / isStalled) hold
// all the timing logic and are side-effect free, so the stall decision can be
// reasoned about (and unit tested) in isolation from the browser.

/** One reading of the progress signals; each key is a monotonic counter. */
export type ProgressSample = Record<string, number>;

export interface StallTracker {
  /** Last observed value per signal. */
  last: ProgressSample;
  /** Timestamp (ms) at which any signal last advanced. */
  lastAdvanceAt: number;
}

export function initStallTracker(now: number): StallTracker {
  return { last: {}, lastAdvanceAt: now };
}

/**
 * Fold a new sample into the tracker. Progress is considered to have advanced
 * if ANY signal increased (a new signal appearing counts as advancing). This
 * mixing-safe approach means we never confuse the different scales of
 * `framesDecoded` (thousands), `bytesReceived` (millions) and `currentTime`
 * (seconds): each is compared only against its own previous value.
 *
 * Non-finite values and missing signals are ignored so a transient
 * `getStats()` hiccup does not reset the stall clock.
 */
export function trackProgress(
  prev: StallTracker,
  sample: ProgressSample,
  now: number,
): StallTracker {
  let advanced = false;
  const merged: ProgressSample = { ...prev.last };
  for (const [key, value] of Object.entries(sample)) {
    if (!Number.isFinite(value)) continue;
    const prevValue = prev.last[key];
    if (prevValue === undefined || value > prevValue) advanced = true;
    merged[key] = value;
  }
  return {
    last: merged,
    lastAdvanceAt: advanced ? now : prev.lastAdvanceAt,
  };
}

/** True once no signal has advanced for at least `thresholdMs`. */
export function isStalled(
  tracker: StallTracker,
  now: number,
  thresholdMs: number,
): boolean {
  return now - tracker.lastAdvanceAt >= thresholdMs;
}

/**
 * After a stall, wait this long before the first `online` check (and, on the
 * grid tiles, the redial): server silence window 5 s (`livenessSilence`) +
 * liveness sample TTL 1 s (`livenessSampleTTL`) − the 3 s the watchdog has
 * already waited + 0.5 s margin. Earlier, the server still reports the silent
 * path online and MediaMTX still accepts a WHEP dial to it.
 */
export const STALL_FIRST_POLL_MS = 3500;

export interface WatchdogHandle {
  stop(): void;
}

export interface StallWatchdogParams {
  pc: RTCPeerConnection;
  video: HTMLVideoElement | null;
  /** Fired at most once, when a stall is declared; wall-clock ms of the last progress. */
  onStall(lastProgressAt: number): void;
  /** How often to sample (default 500 ms). */
  sampleIntervalMs?: number;
  /** Declare a stall after this much frozen time (default 3000 ms). */
  stallThresholdMs?: number;
  now?: () => number;
}

/**
 * Start sampling media progress. Prefers inbound-rtp `framesDecoded` /
 * `bytesReceived` from `getStats()` and always also samples the video element's
 * `currentTime` as a proven fallback. Calls `onStall` exactly once when
 * progress has been frozen past the threshold, then stops itself. The caller
 * must still call `stop()` on unmount / reconnect to avoid leaking the interval.
 */
export function startStallWatchdog(params: StallWatchdogParams): WatchdogHandle {
  // 500 ms sampling + 3000 ms threshold ⇒ a stall needs ~6 consecutive empty
  // samples. The threshold sits comfortably above the ~2 s video keyframe gap
  // of a static screen and the ~1 s audio-stats granularity, so neither a
  // static screen nor a brief cellular jitter blip triggers a false redial —
  // yet a real publisher stop is still caught in ~3 s, well under the ~10 s ICE
  // disconnect grace (and 'failed' ICE catches hard drops immediately).
  const sampleIntervalMs = params.sampleIntervalMs ?? 500;
  const stallThresholdMs = params.stallThresholdMs ?? 3000;
  const now = params.now ?? (() => Date.now());

  let tracker = initStallTracker(now());
  let stopped = false;
  let sampling = false;

  const timer = window.setInterval(() => void tick(), sampleIntervalMs);

  async function tick(): Promise<void> {
    if (stopped || sampling) return;
    sampling = true;
    try {
      const sample = await readProgress(params.pc, params.video);
      if (stopped) return;
      tracker = trackProgress(tracker, sample, now());
      if (isStalled(tracker, now(), stallThresholdMs)) {
        stopped = true;
        window.clearInterval(timer);
        params.onStall(tracker.lastAdvanceAt);
      }
    } finally {
      sampling = false;
    }
  }

  return {
    stop() {
      stopped = true;
      window.clearInterval(timer);
    },
  };
}

async function readProgress(
  pc: RTCPeerConnection,
  video: HTMLVideoElement | null,
): Promise<ProgressSample> {
  const sample: ProgressSample = {};
  if (video && Number.isFinite(video.currentTime)) {
    sample.currentTime = video.currentTime;
  }
  try {
    const stats = await pc.getStats();
    stats.forEach((report) => {
      const r = report as RTCInboundRtpStreamStats;
      if (r.type === 'inbound-rtp' && r.kind === 'video') {
        if (typeof r.framesDecoded === 'number') sample.framesDecoded = r.framesDecoded;
        if (typeof r.bytesReceived === 'number') sample.bytesReceived = r.bytesReceived;
      }
      // Audio bytes are the key liveness signal: a screen stream of a STATIC
      // screen sends video only at the keyframe cadence (~2 s gaps), so the
      // video signals alone falsely look stalled — but audio RTP keeps flowing
      // continuously (~1 s stats granularity) whenever the publisher is alive
      // (the app always negotiates an Opus track, even with the mic off). A
      // real publisher stop halts audio too, so real stalls are still caught.
      if (r.type === 'inbound-rtp' && r.kind === 'audio') {
        if (typeof r.bytesReceived === 'number') sample.audioBytesReceived = r.bytesReceived;
      }
    });
  } catch {
    // getStats can reject on a closing PC; treat as "no new signal".
  }
  return sample;
}
