// Minimal hand-rolled WHEP client (WebRTC-HTTP Egress Protocol).
// Dials the MediaMTX WHEP endpoint with HTTP Basic auth and returns a
// session handle; the caller owns reconnect policy.

export interface WhepCallbacks {
  onTrack(stream: MediaStream): void;
  onConnected(): void;
  /** Fired at most once, when the connection is lost. */
  onDown(): void;
  /**
   * Fired at most once when the server ended the session (receiver transport
   * closed) while the player did not close it itself.
   */
  onEnded?(): void;
}

export interface WhepSession {
  /** The live peer connection, exposed so callers can run a media-flow
   *  watchdog (getStats) independent of ICE state. */
  readonly pc: RTCPeerConnection;
  close(): void;
}

/**
 * Non-201 response from the WHEP endpoint. Status 404 means no publisher is
 * currently active on the path (MediaMTX: "no stream is available"), which
 * callers should treat as "stream offline", not as a connection error.
 */
export class WhepError extends Error {
  constructor(public readonly status: number) {
    super(`WHEP: unexpected status ${status}`);
    this.name = 'WhepError';
  }
}

/**
 * `playoutDelayHint` is a non-standard Chromium property on RTCRtpReceiver
 * (a number of seconds) not present in the TS lib DOM types. This minimal
 * augmentation lets us set it under strict typing without `@ts-ignore`.
 */
interface ReceiverWithPlayoutDelay {
  playoutDelayHint?: number;
}

/**
 * Request the minimum playout buffering on a receiver.
 *
 * Tradeoff: a `playoutDelayHint` of 0 asks the browser to render frames as
 * soon as possible, minimising glass-to-glass latency at the cost of
 * smoothness — with a near-empty jitter buffer, packet jitter/loss on a weak
 * link is more likely to cause visible stutter. This matches the user's
 * explicit preference for lowest latency over smoothness on cellular.
 */
function requestLowLatencyPlayout(receiver: RTCRtpReceiver | undefined): void {
  if (!receiver) return;
  const r = receiver as RTCRtpReceiver & ReceiverWithPlayoutDelay;
  try {
    if (typeof r.playoutDelayHint === 'number' || 'playoutDelayHint' in r) {
      r.playoutDelayHint = 0;
    }
  } catch {
    // Property is read-only / unsupported in this browser; ignore.
  }
}

export async function startWhep(
  url: string,
  username: string,
  password: string,
  cb: WhepCallbacks,
): Promise<WhepSession> {
  const pc = new RTCPeerConnection();
  let closed = false;
  let downFired = false;
  let endedFired = false;
  let disconnectTimer: number | undefined;

  const down = () => {
    if (closed || downFired) return;
    downFired = true;
    cb.onDown();
  };

  pc.addTransceiver('video', { direction: 'recvonly' });
  pc.addTransceiver('audio', { direction: 'recvonly' });
  pc.ontrack = (ev) => {
    // Ask for minimal playout buffering as soon as a receiver appears.
    requestLowLatencyPlayout(ev.receiver);
    const stream = ev.streams[0];
    if (stream) cb.onTrack(stream);
  };
  pc.onconnectionstatechange = () => {
    switch (pc.connectionState) {
      case 'connected':
        window.clearTimeout(disconnectTimer);
        if (!closed) cb.onConnected();
        break;
      case 'failed':
        down();
        break;
      case 'disconnected':
        // Give ICE a short grace period to recover before redialing.
        window.clearTimeout(disconnectTimer);
        disconnectTimer = window.setTimeout(() => {
          if (pc.connectionState === 'disconnected') down();
        }, 4000);
        break;
    }
  };

  const offer = await pc.createOffer();
  await pc.setLocalDescription(offer);
  await waitForIceGathering(pc, 2000);

  const authHeader = `Basic ${btoa(`${username}:${password}`)}`;
  let resourceUrl: string | null = null;
  try {
    const resp = await fetch(url, {
      method: 'POST',
      headers: {
        Authorization: authHeader,
        'Content-Type': 'application/sdp',
      },
      body: pc.localDescription?.sdp ?? offer.sdp ?? '',
    });
    if (resp.status !== 201) {
      throw new WhepError(resp.status);
    }
    const loc = resp.headers.get('Location');
    if (loc) resourceUrl = new URL(loc, url).toString();
    const answer = await resp.text();
    await pc.setRemoteDescription({ type: 'answer', sdp: answer });
    // Receivers are guaranteed to exist once the answer is applied; re-apply
    // the low-latency hint here in case ontrack fired before it took effect.
    for (const receiver of pc.getReceivers()) requestLowLatencyPlayout(receiver);
    // The receiver transport closes within ~0.3 s of the publisher stopping,
    // long before pc.connectionState changes.
    const transport = pc.getReceivers()[0]?.transport;
    if (transport) {
      transport.addEventListener('statechange', () => {
        if (transport.state !== 'closed' || closed || endedFired) return;
        endedFired = true;
        cb.onEnded?.();
      });
    }
  } catch (err) {
    pc.close();
    throw err;
  }

  return {
    pc,
    close() {
      closed = true;
      window.clearTimeout(disconnectTimer);
      pc.close();
      if (resourceUrl) {
        // Best-effort session teardown on the server.
        void fetch(resourceUrl, {
          method: 'DELETE',
          headers: { Authorization: authHeader },
        }).catch(() => {});
      }
    },
  };
}

function waitForIceGathering(pc: RTCPeerConnection, timeoutMs: number): Promise<void> {
  if (pc.iceGatheringState === 'complete') return Promise.resolve();
  return new Promise((resolve) => {
    const timer = window.setTimeout(finish, timeoutMs);
    function finish() {
      window.clearTimeout(timer);
      pc.removeEventListener('icegatheringstatechange', check);
      resolve();
    }
    function check() {
      if (pc.iceGatheringState === 'complete') finish();
    }
    pc.addEventListener('icegatheringstatechange', check);
  });
}
