import {
  LANGUAGES,
  languageName,
  setLanguage,
  t,
  useLanguage,
  type Language,
} from '../i18n/strings';

/**
 * UI language select for the top bar and the pages without one. Shows the
 * language code, so that an admin's top bar stays one row at 1280 px; the
 * transparent native select over it lists the languages by their own names
 * and is what keyboards and screen readers use.
 */
export default function LanguageSwitch() {
  const language = useLanguage();
  return (
    <span className="lang-switch">
      <span aria-hidden="true">{language.toUpperCase()}</span>
      <select
        aria-label={t.common.language}
        value={language}
        onChange={(e) => setLanguage(e.target.value as Language)}
      >
        {LANGUAGES.map((l) => (
          <option key={l} value={l} lang={l}>
            {languageName(l)}
          </option>
        ))}
      </select>
    </span>
  );
}
