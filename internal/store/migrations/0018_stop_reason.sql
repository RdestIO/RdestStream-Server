-- +goose Up
-- Why a stream stopped, shown to viewers while it is offline. stop_reason is
-- written by the paired phone's stop report and by unpairing / re-pairing;
-- 'no_signal' is computed by the server, never stored, so it is not in the
-- CHECK. last_publish_at is stamped when a publish is authorized; it clears
-- the reason, and stop reports older than it are ignored.
ALTER TABLE streams
  ADD COLUMN stop_reason text NULL CHECK (stop_reason IN
    ('device_stop','panel_stop','system_stop','usb_grabber_lost','device_error','unpaired')),
  ADD COLUMN stop_reason_at timestamptz NULL,
  ADD COLUMN last_publish_at timestamptz NULL;

-- +goose Down
ALTER TABLE streams
  DROP COLUMN last_publish_at,
  DROP COLUMN stop_reason_at,
  DROP COLUMN stop_reason;
