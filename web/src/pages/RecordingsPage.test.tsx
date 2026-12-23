import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from 'vitest';
import { ApiError } from '../api/client';
import type { Recording } from '../api/types';
import { t } from '../i18n/strings';
import RecordingsPage from './RecordingsPage';

const api = vi.hoisted(() => ({
  recordings: vi.fn<() => Promise<{ recordings: Recording[] }>>(),
  deleteRecording: vi.fn<() => Promise<void>>(),
  deleteUpload: vi.fn<() => Promise<void>>(),
  playback: vi.fn<() => Promise<{ whep_url: string; username: string; password: string; expires_at: string }>>(),
  streams: vi.fn<() => Promise<{ streams: { id: string; name: string }[] }>>(),
  adminStreams: vi.fn<() => Promise<{ streams: { id: string; record_enabled: boolean }[] }>>(),
  setRecordingLabel: vi.fn<() => Promise<void>>(),
  setUploadLabel: vi.fn<() => Promise<void>>(),
}));

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  api,
}));

vi.mock('../auth/AuthContext', () => ({
  useAuth: () => ({ session: { isAdmin: true } }),
}));

function fmt(iso: string): string {
  return new Date(iso).toLocaleTimeString('en-US', { hour: 'numeric', minute: '2-digit' });
}

const joined: Recording = {
  source: 'server',
  start: '2026-12-16T09:00:00Z',
  end: '2026-12-16T09:42:00Z',
  duration_seconds: 2400,
  name: null,
  size_bytes: 1000,
  piece_count: 3,
  in_progress: false,
};

const upload: Recording = {
  source: 'app',
  id: 'u1',
  device_name: 'Pixel 8',
  start: '2026-12-16T08:00:00Z',
  duration_seconds: 600,
  name: null,
  size_bytes: 1234,
};

function renderPage(recordings: Recording[]) {
  api.recordings.mockResolvedValue({ recordings });
  render(
    <MemoryRouter initialEntries={['/recordings/s1']}>
      <Routes>
        <Route path="/recordings/:id" element={<RecordingsPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

/** The list rows, once the list has loaded. */
async function rows(): Promise<HTMLElement[]> {
  return screen.findAllByRole('listitem');
}

// The player's media error lines (logMediaError) stay out of the test
// output; any other warning fails the test.
let warn: MockInstance<typeof console.warn>;

beforeEach(() => {
  warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
  api.playback.mockResolvedValue({ whep_url: '', username: '', password: 'tok', expires_at: '' });
  api.streams.mockResolvedValue({ streams: [{ id: 's1', name: 'Checkout 1' }] });
  api.adminStreams.mockResolvedValue({ streams: [{ id: 's1', record_enabled: true }] });
});

afterEach(() => {
  const untagged = warn.mock.calls.filter((call) => call[0] !== '[recording-player]');
  vi.clearAllMocks();
  vi.restoreAllMocks();
  expect(untagged).toEqual([]);
});

describe('RecordingsPage', () => {
  it('shows one row with piece count and the end from the list', async () => {
    renderPage([joined]);
    const [row] = await rows();
    expect(row.textContent).toContain('3 parts');
    expect(row.textContent).toContain(`${fmt(joined.start)}–${fmt(joined.end!)}`);
    expect(fmt(joined.end!)).not.toBe(fmt('2026-12-16T09:40:00Z')); // not start + duration
  });

  // The Polish forms: src/i18n/strings.test.tsx.
  it('uses the plural forms of the piece count', () => {
    expect(t.recordings.pieces(1)).toBe('1 part');
    expect(t.recordings.pieces(2)).toBe('2 parts');
    expect(t.recordings.pieces(21)).toBe('21 parts');
  });

  it('shows the piece count of a named recording', async () => {
    renderPage([{ ...joined, name: 'Night shift' }]);
    const [row] = await rows();
    expect(row.textContent).toContain('Night shift');
    expect(row.textContent).toContain('3 parts');
  });

  it('omits the piece count for a single piece', async () => {
    renderPage([{ ...joined, piece_count: 1, end: '2026-12-16T09:40:00Z' }]);
    const [row] = await rows();
    expect(row.textContent).not.toContain('part');
    expect(row.textContent).toContain(`${fmt(joined.start)}–${fmt('2026-12-16T09:40:00Z')}`);
  });

  it('disables delete while recording', async () => {
    renderPage([{ ...joined, in_progress: true }, upload]);
    const [live, app] = await rows();
    const button = (row: HTMLElement, name: string) =>
      within(row).getByRole<HTMLButtonElement>('button', { name });
    expect(button(live, t.recordings.delete).disabled).toBe(true);
    expect(button(live, t.recordings.rename).disabled).toBe(false);
    expect(button(live, t.recordings.download).disabled).toBe(false);
    expect(button(app, t.recordings.delete).disabled).toBe(false);
  });

  it('reloads the list after a failed delete', async () => {
    api.deleteRecording.mockRejectedValue(new Error('502'));
    renderPage([joined]);
    const [row] = await rows();
    fireEvent.click(within(row).getByRole('button', { name: t.recordings.delete }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t.recordings.delete }));
    await screen.findByText(t.recordings.deleteError);
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
  });

  // The recording grew since the list was loaded (a session joined): the
  // server refuses, the list reloads and shows it as it is now.
  it('deletes what the list showed and reloads when the recording changed', async () => {
    api.deleteRecording.mockRejectedValue(new ApiError(409, 'recording_changed', 'changed'));
    renderPage([joined]);
    const [row] = await rows();
    api.recordings.mockResolvedValue({ recordings: [{ ...joined, piece_count: 4, end: '2026-12-16T09:55:00Z' }] });
    fireEvent.click(within(row).getByRole('button', { name: t.recordings.delete }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t.recordings.delete }));
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    expect(api.deleteRecording).toHaveBeenCalledWith('s1', joined.start, joined.end);
    const [fresh] = await rows();
    await waitFor(() => expect(fresh.textContent).toContain('4 parts'));
    expect(screen.queryByText(t.recordings.deleteError)).toBeNull(); // the row changed; nothing failed
  });

  it('clears an earlier delete error when a later delete succeeds', async () => {
    api.deleteRecording.mockRejectedValueOnce(new Error('502')).mockResolvedValueOnce(undefined);
    renderPage([joined]);
    const del = async () => {
      const [row] = await rows();
      fireEvent.click(within(row).getByRole('button', { name: t.recordings.delete }));
      fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t.recordings.delete }));
    };
    await del();
    await screen.findByText(t.recordings.deleteError);
    await del();
    await waitFor(() => expect(api.deleteRecording).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(screen.queryByText(t.recordings.deleteError)).toBeNull());
  });

  it('plays and downloads the same URL', async () => {
    let n = 0;
    api.playback.mockImplementation(async () => ({ whep_url: '', username: '', password: `tok${++n}`, expires_at: '' }));
    const hrefs: (string | null)[] = [];
    vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
      hrefs.push(this.getAttribute('href'));
    });
    renderPage([joined]);
    const [row] = await rows();
    fireEvent.click(within(row).getAllByRole('button')[0]);
    const video = await waitFor(() => {
      const v = document.querySelector('video');
      expect(v).not.toBeNull();
      return v!;
    });
    const src = video.getAttribute('src');
    expect(src).toContain('whole=1');

    fireEvent.click(within(row).getByRole('button', { name: t.recordings.download }));
    await waitFor(() => expect(hrefs).toHaveLength(1));
    // Each fetches its own token; everything else is the same.
    const withoutToken = (u: string | null) => {
      const url = new URL(u ?? '', 'http://panel');
      url.searchParams.delete('token');
      return url.toString();
    };
    expect(withoutToken(hrefs[0])).toBe(withoutToken(src));
  });

  /** Opens the player of the first row and returns its <video>. */
  async function play(): Promise<HTMLVideoElement> {
    const [row] = await rows();
    fireEvent.click(within(row).getAllByRole('button')[0]);
    return waitFor(() => {
      const v = document.querySelector('video');
      expect(v).not.toBeNull();
      return v!;
    });
  }

  /** Playback tokens tok1, tok2, … one per fetch. */
  function countedTokens() {
    let n = 0;
    api.playback.mockImplementation(async () => ({ whep_url: '', username: '', password: `tok${++n}`, expires_at: '' }));
  }

  // The token expires after 5 minutes; the next range request (a seek)
  // fails. A recording in progress resumes like any other.
  it('resumes a recording in progress with a fresh token at the same position', async () => {
    countedTokens();
    const playSpy = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    expect(video.getAttribute('src')).toContain('token=tok1');
    Object.defineProperty(video, 'currentTime', { value: 312, writable: true, configurable: true });

    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.loadedMetadata(video);
    expect(video.currentTime).toBe(312);
    expect(playSpy).toHaveBeenCalled();
    expect(api.recordings).toHaveBeenCalledTimes(1);
    expect(document.querySelector('video')).toBe(video);
  });

  it('closes the player and reloads when the retry with a fresh token fails too', async () => {
    countedTokens();
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    expect(api.recordings).toHaveBeenCalledTimes(1);

    fireEvent.error(video);
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
  });

  it('delete follows the reload after the player closed', async () => {
    countedTokens();
    renderPage([{ ...joined, in_progress: true }]);
    const [row] = await rows();
    expect(within(row).getByRole<HTMLButtonElement>('button', { name: t.recordings.delete }).disabled).toBe(true);
    api.recordings.mockResolvedValue({ recordings: [{ ...joined, in_progress: false }] });
    const video = await play();
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.error(video);
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
    const [fresh] = await rows();
    await waitFor(() =>
      expect(within(fresh).getByRole<HTMLButtonElement>('button', { name: t.recordings.delete }).disabled).toBe(false),
    );
  });

  it('judges a failed retry by the reloaded list, not the row clicked', async () => {
    countedTokens();
    api.setRecordingLabel.mockResolvedValue(undefined);
    renderPage([joined]); // closed when clicked
    const [row] = await rows();
    const video = await play();
    // A rename reloads the list; the recording is now in progress.
    api.recordings.mockResolvedValue({ recordings: [{ ...joined, in_progress: true }] });
    fireEvent.click(within(row).getByRole('button', { name: t.recordings.rename }));
    fireEvent.change(screen.getByLabelText(t.recordings.renameLabel), { target: { value: 'Morning' } });
    fireEvent.click(screen.getByRole('button', { name: t.recordings.renameSave }));
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    expect(document.querySelector('video')).toBe(video);

    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.error(video);
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(3));
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
  });

  // A token refreshed within the second it was issued is the same string:
  // the retry must still request the media again.
  it('retries with a new request when the fresh token is the same string', async () => {
    renderPage([joined]); // every fetch returns token "tok"
    const video = await play();
    const first = video.getAttribute('src');
    fireEvent.error(video);
    await waitFor(() => expect(api.playback).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(video.getAttribute('src')).not.toBe(first));
    expect(video.getAttribute('src')).toContain('token=tok');
    expect(video.getAttribute('src')).toContain('whole=1');
  });

  it('shows the player error when the retry of a closed recording fails', async () => {
    renderPage([joined]);
    const video = await play();
    const first = video.getAttribute('src');
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).not.toBe(first));
    fireEvent.error(video);
    await screen.findByText(t.recordings.playerError);
    expect(api.recordings).toHaveBeenCalledTimes(1);
  });

  it('closes and reloads when the retry of a recording in progress fails', async () => {
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    const first = video.getAttribute('src');
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).not.toBe(first));
    fireEvent.error(video);
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
  });

  // One retry per loaded source: a retry that fails, however late, ends in
  // a visible state instead of another refresh.
  it('does not retry again when the retried request fails late', async () => {
    const now = vi.spyOn(Date, 'now').mockReturnValue(1_000_000);
    renderPage([joined]);
    const video = await play();
    const first = video.getAttribute('src');
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).not.toBe(first));
    now.mockReturnValue(1_000_000 + 20_000); // the retried request fails 20 s later
    fireEvent.error(video);
    await screen.findByText(t.recordings.playerError);
    expect(api.playback).toHaveBeenCalledTimes(2);
  });

  /** Sets the element's playback state as the browser would. */
  function at(video: HTMLVideoElement, position: number, playing = true) {
    Object.defineProperty(video, 'currentTime', { value: position, writable: true, configurable: true });
    Object.defineProperty(video, 'paused', { value: !playing, configurable: true });
  }

  /** The element plays on to position: a timeupdate there. */
  function playTo(video: HTMLVideoElement, position: number) {
    at(video, position);
    fireEvent.timeUpdate(video);
  }

  // The token expires every 5 minutes: each expiry after playback went on
  // past the last failure gets its own retry and resumes.
  it('resumes after each token expiry once playback went on', async () => {
    countedTokens();
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([joined]);
    const video = await play();
    fireEvent.loadedMetadata(video);
    for (const [n, pos] of [[2, 300], [3, 610]] as const) {
      at(video, pos, false); // paused, then a seek after the token expired
      fireEvent.error(video);
      await waitFor(() => expect(video.getAttribute('src')).toContain(`token=tok${n}`));
      fireEvent.loadedMetadata(video);
      expect(video.currentTime).toBe(pos);
      playTo(video, pos + 2.5);
    }
    expect(screen.queryByText(t.recordings.playerError)).toBeNull();
  });

  // A part that cannot be played: the error comes back at the same position
  // after the retried source loaded. One retry, then the error, nothing more.
  it('gives up when the error returns at the same position after the retry loaded', async () => {
    countedTokens();
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([joined]);
    const video = await play();
    fireEvent.loadedMetadata(video);
    playTo(video, 64);
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.loadedMetadata(video); // loads, seeks back to 64
    playTo(video, 64.5); // a little progress, under 2 s
    fireEvent.error(video);
    await screen.findByText(t.recordings.playerError);
    expect(api.playback).toHaveBeenCalledTimes(2);
    expect(document.querySelector('video')).toBeNull();
  });

  it('closes and reloads a recording in progress when the error returns at the same position', async () => {
    countedTokens();
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    fireEvent.loadedMetadata(video);
    playTo(video, 64);
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.loadedMetadata(video);
    fireEvent.error(video);
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
    expect(api.playback).toHaveBeenCalledTimes(2);
  });

  // The user seeks elsewhere and playback goes on there: a later error gets
  // a retry again.
  it('retries again after the user sought elsewhere and playback went on', async () => {
    countedTokens();
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([joined]);
    const video = await play();
    fireEvent.loadedMetadata(video);
    playTo(video, 64);
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.loadedMetadata(video);
    at(video, 10);
    fireEvent.seeking(video);
    playTo(video, 12.5);
    playTo(video, 64);
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok3'));
    expect(screen.queryByText(t.recordings.playerError)).toBeNull();
  });

  // Backstop: at most 3 retries per opened recording per minute.
  it('stops after 3 retries within a minute', async () => {
    countedTokens();
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    renderPage([joined]);
    const video = await play();
    fireEvent.loadedMetadata(video);
    let pos = 10;
    for (const n of [2, 3, 4]) {
      playTo(video, pos);
      fireEvent.error(video);
      await waitFor(() => expect(video.getAttribute('src')).toContain(`token=tok${n}`));
      fireEvent.loadedMetadata(video);
      pos += 5;
      playTo(video, pos); // went on 5 s past the failure: the retry is armed again
    }
    fireEvent.error(video);
    await screen.findByText(t.recordings.playerError);
    expect(api.playback).toHaveBeenCalledTimes(4);
  });

  // One console line per media error, with what the browser says about it
  // and never the URL or the token.
  it('logs one line per media error, without the token', async () => {
    countedTokens();
    renderPage([joined]);
    const video = await play();
    at(video, 64);
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn.mock.calls[0][0]).toBe('[recording-player]');
    expect(warn.mock.calls[0][1]).toMatchObject({ at: 64, retry: 1, outcome: 'retry' });
    expect(Object.keys(warn.mock.calls[0][1] as object).sort()).toEqual(
      ['at', 'code', 'message', 'networkState', 'outcome', 'readyState', 'retry', 'size'],
    );

    fireEvent.error(video);
    await screen.findByText(t.recordings.playerError);
    expect(warn).toHaveBeenCalledTimes(2);
    expect(warn.mock.calls[1][1]).toMatchObject({ retry: 1, outcome: 'error-shown' });
    const logged = JSON.stringify(warn.mock.calls);
    expect(logged).not.toMatch(/token|tok\d|\/api\//);
  });

  it('logs the closing of a recording in progress', async () => {
    countedTokens();
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    fireEvent.error(video);
    await waitFor(() => expect(video.getAttribute('src')).toContain('token=tok2'));
    fireEvent.error(video);
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
    expect(warn.mock.calls.map((c) => (c[1] as { outcome: string }).outcome)).toEqual(['retry', 'closed']);
  });

  // --- Damaged frames: the decoder refuses them (MEDIA_ERR_DECODE) and the
  // player skips past them in 1 s steps.

  /** The element reports a decode error at position. */
  function decodeError(video: HTMLVideoElement, position: number) {
    Object.defineProperty(video, 'error', {
      value: { code: 3, message: 'PIPELINE_ERROR_DECODE: VideoToolbox -12909' },
      configurable: true,
    });
    at(video, position);
    fireEvent.error(video);
  }

  /** The retried source with token n loads. */
  async function reloaded(video: HTMLVideoElement, n: number) {
    await waitFor(() => expect(video.getAttribute('src')).toContain(`token=tok${n}`));
    Object.defineProperty(video, 'error', { value: null, configurable: true });
    fireEvent.loadedMetadata(video);
  }

  function mediaMocks() {
    countedTokens();
    return {
      play: vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined),
      pause: vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {}),
    };
  }

  it('skips 1 s past a decode error', async () => {
    mediaMocks();
    renderPage([joined]);
    const video = await play();
    decodeError(video, 60.96);
    await reloaded(video, 2);
    expect(video.getAttribute('src')).toContain('retry=1');
    expect(video.currentTime).toBeCloseTo(61.96, 6);
  });

  it('steps on until playback goes on, then plays', async () => {
    const { play: playSpy } = mediaMocks();
    renderPage([joined]);
    const video = await play();
    decodeError(video, 60.96);
    for (const n of [2, 3, 4]) {
      await reloaded(video, n);
      decodeError(video, 60.96 + n - 1); // fails again where it resumed
    }
    await reloaded(video, 5);
    expect(video.currentTime).toBeCloseTo(64.96, 6);
    playTo(video, 67.5);
    expect(screen.queryByText(t.recordings.playerError)).toBeNull();
    expect(document.querySelector('video')).toBe(video);
    expect(playSpy).toHaveBeenCalled();
    expect(api.playback).toHaveBeenCalledTimes(5); // decode skips are outside the 3-per-minute cap
  });

  it('shows the player error after ten failed steps', async () => {
    mediaMocks();
    renderPage([joined]);
    const video = await play();
    decodeError(video, 60.96);
    for (let step = 1; step <= 10; step++) {
      await reloaded(video, step + 1);
      decodeError(video, 60.96 + step);
    }
    await screen.findByText(t.recordings.playerError);
    expect(api.playback).toHaveBeenCalledTimes(11);
  });

  it('closes a recording in progress after ten failed steps and reloads the list', async () => {
    mediaMocks();
    renderPage([{ ...joined, in_progress: true }]);
    const video = await play();
    decodeError(video, 60.96);
    for (let step = 1; step <= 10; step++) {
      await reloaded(video, step + 1);
      decodeError(video, 60.96 + step);
    }
    await waitFor(() => expect(api.recordings).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
  });

  it('gives a later damaged spot its own steps', async () => {
    mediaMocks();
    renderPage([joined]);
    const video = await play();
    decodeError(video, 60.96);
    await reloaded(video, 2);
    playTo(video, 64.5); // past the damage
    decodeError(video, 200);
    await reloaded(video, 3);
    expect(video.currentTime).toBe(201);
  });

  it('ends quietly when the next step would pass the end of the recording', async () => {
    mediaMocks();
    renderPage([{ ...joined, duration_seconds: 65 }]);
    const video = await play();
    decodeError(video, 60.96);
    for (const n of [2, 3, 4, 5]) {
      await reloaded(video, n);
      decodeError(video, 60.96 + n - 1);
    }
    // 65.96 would be past the end (65 s): no reload, no error.
    await waitFor(() => expect((warn.mock.calls.at(-1)?.[1] as { outcome: string }).outcome).toBe('end'));
    expect(api.playback).toHaveBeenCalledTimes(5);
    expect(screen.queryByText(t.recordings.playerError)).toBeNull();
    expect(document.querySelector('video')).toBe(video);
  });

  it('keeps paused, rate, volume and mute across a skip', async () => {
    const { play: playSpy, pause } = mediaMocks();
    renderPage([joined]);
    const video = await play();
    for (const [prop, value] of [['playbackRate', 1.5], ['volume', 0.4], ['muted', true]] as const) {
      Object.defineProperty(video, prop, { value, writable: true, configurable: true });
    }
    fireEvent.pause(video); // the viewer paused, then sought onto the damage
    decodeError(video, 30);
    for (const [prop, reset] of [['playbackRate', 1], ['volume', 1], ['muted', false]] as const) {
      Object.defineProperty(video, prop, { value: reset, writable: true, configurable: true }); // a reload resets them
    }
    playSpy.mockClear();
    await reloaded(video, 2);
    expect(video.currentTime).toBe(31);
    expect(video.playbackRate).toBe(1.5);
    expect(video.volume).toBe(0.4);
    expect(video.muted).toBe(true);
    expect(pause).toHaveBeenCalled();
    expect(playSpy).not.toHaveBeenCalled();

    fireEvent.play(video); // playing when the next damaged spot comes
    playTo(video, 40);
    decodeError(video, 90);
    await reloaded(video, 3);
    expect(playSpy).toHaveBeenCalled();
  });

  it('logs skips with from and to, without the token', async () => {
    mediaMocks();
    renderPage([joined]);
    const video = await play();
    decodeError(video, 60.96);
    await reloaded(video, 2);
    expect(warn).toHaveBeenCalledTimes(1);
    expect(warn.mock.calls[0][1]).toMatchObject({ code: 3, outcome: 'skip', from: 60.96, retry: 1 });
    expect((warn.mock.calls[0][1] as { to: number }).to).toBeCloseTo(61.96, 6);
    expect(JSON.stringify(warn.mock.calls)).not.toMatch(/token|tok\d|\/api\//);
  });

  it('stops after 60 skip steps in one opened recording', async () => {
    mediaMocks();
    renderPage([joined]);
    const video = await play();
    let n = 1;
    for (let incident = 1; incident <= 20; incident++) {
      const origin = incident * 100;
      for (let step = 0; step < 3; step++) {
        decodeError(video, origin + step);
        await reloaded(video, ++n);
      }
      playTo(video, origin + 5.5); // past this damage
    }
    expect(api.playback).toHaveBeenCalledTimes(61);
    decodeError(video, 2300);
    await screen.findByText(t.recordings.playerError);
    expect(api.playback).toHaveBeenCalledTimes(61);
  });

  it('closes the player after a failed delete of the recording it plays', async () => {
    api.deleteRecording.mockRejectedValue(new Error('502'));
    renderPage([joined]);
    const [row] = await rows();
    fireEvent.click(within(row).getAllByRole('button')[0]);
    await waitFor(() => expect(document.querySelector('video')).not.toBeNull());
    fireEvent.click(within(row).getByRole('button', { name: t.recordings.delete }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: t.recordings.delete }));
    await screen.findByText(t.recordings.deleteError);
    await waitFor(() => expect(document.querySelector('video')).toBeNull());
  });

  it('keeps the list on a media error of a closed recording', async () => {
    renderPage([joined]);
    const [row] = await rows();
    fireEvent.click(within(row).getAllByRole('button')[0]);
    const video = await waitFor(() => {
      const v = document.querySelector('video');
      expect(v).not.toBeNull();
      return v!;
    });
    fireEvent.error(video);
    await waitFor(() => expect(api.playback).toHaveBeenCalledTimes(2)); // token refresh
    expect(api.recordings).toHaveBeenCalledTimes(1);
  });
});
