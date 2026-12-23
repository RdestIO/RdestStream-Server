import { cleanup } from '@testing-library/react';
import { afterEach, beforeEach } from 'vitest';
import { initLanguage } from '../i18n/strings';

// Tests run in English, formatted as en-US: the browser prefers en-US and
// no choice is stored. Set here, not taken from jsdom's defaults; a test of
// another language changes both, and the next test starts from this again.
beforeEach(() => {
  Object.defineProperty(window.navigator, 'languages', {
    configurable: true,
    get: () => ['en-US'],
  });
  window.localStorage.clear();
  initLanguage();
});

// Vitest globals are off, so testing-library cannot register its own cleanup.
afterEach(() => {
  cleanup();
});
