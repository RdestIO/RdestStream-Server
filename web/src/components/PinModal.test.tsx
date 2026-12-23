import { render, screen } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { pl } from '../i18n/pl';
import { setLanguage, t } from '../i18n/strings';
import PinModal from './PinModal';

afterEach(() => {
  vi.useRealTimers();
});

describe('PinModal', () => {
  it('shows this server’s address for entering the PIN by hand', () => {
    render(
      <PinModal
        data={{ streamName: 'Checkout 1', pin: '483920', expiresAt: '2999-01-01T00:00:00Z' }}
        onClose={() => {}}
      />,
    );
    const field = screen.getByText(t.pin.serverLabel).closest('.copy-field')!;
    expect(field.querySelector('.copy-value')!.textContent).toBe(window.location.origin);
  });

  it('keeps the server address and drops the QR code content once the PIN has expired', () => {
    render(
      <PinModal
        data={{ streamName: 'Checkout 1', pin: '483920', expiresAt: '2000-01-01T00:00:00Z' }}
        onClose={() => {}}
      />,
    );
    expect(screen.getByText(t.pin.expired)).toBeTruthy();
    const field = screen.getByText(t.pin.serverLabel).closest('.copy-field')!;
    expect(field.querySelector('.copy-value')!.textContent).toBe(window.location.origin);
    expect(screen.queryByText(t.pin.payloadLabel)).toBeNull();
  });

  it('counts down in the dictionary’s word order', () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    vi.setSystemTime(new Date('2026-12-22T12:00:00Z'));
    const data = { streamName: 'Checkout 1', pin: '483920', expiresAt: '2026-12-22T12:09:30Z' };
    const { unmount } = render(<PinModal data={data} onClose={() => {}} />);
    expect(screen.getByText('PIN expires in 09:30')).toBeTruthy();
    unmount();

    setLanguage('pl');
    render(<PinModal data={data} onClose={() => {}} />);
    expect(screen.getByText(pl.pin.expiresIn('09:30'))).toBeTruthy();
  });
});
