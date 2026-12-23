package api

import (
	"os"
	"regexp"
	"testing"
)

// The bundled APK's version bumps on every app release, so assert the parser
// returns a valid semver and some versionCode rather than specific values
// (which would break on every bump). This exercises apkVersionInfo against a
// real binary AXML.
var semverRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

func TestApkVersionInfoRealAPK(t *testing.T) {
	const p = "../../apk/rdeststream.apk"
	if _, err := os.Stat(p); err != nil {
		t.Skip("no local APK to check")
	}
	name, code := apkVersionInfo(p)
	if !semverRe.MatchString(name) {
		t.Fatalf("apkVersionInfo name = %q, want a semver like X.Y.Z", name)
	}
	if code <= 0 {
		t.Fatalf("apkVersionInfo code = %d, want the APK's versionCode", code)
	}
}
