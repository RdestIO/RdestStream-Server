import AppHeader from '../components/AppHeader';

/**
 * Module replacement for a page component in App tests: the page name, and
 * the real AppHeader (its logout button) where the real page has one.
 */
export function pageStub(name: string, withHeader = true) {
  return {
    default: function PageStub() {
      return (
        <>
          {withHeader && <AppHeader active="streams" />}
          <main>{name}</main>
        </>
      );
    },
  };
}
