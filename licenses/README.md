# Licence texts for the runtime image

Verbatim licence texts of the Alpine packages in the container image. The
Dockerfile copies this directory to `/licenses/texts/` in the image, and
`scripts/image-licenses.sh` checks during the build that every licence of
every installed package has its text here, or is one whose text is the
package's own copyright notice (listed in `/licenses/alpine-packages.md`).

| File | Licence | Published at | sha256 |
|---|---|---|---|
| `GPL-2.0.txt` | GNU GPL version 2 | https://www.gnu.org/licenses/old-licenses/gpl-2.0.txt | `edaef632cbb643e4e7a221717a6c441a4c1a7c918e6e4d56debc3d8739b233f6` |
| `GPL-3.0.txt` | GNU GPL version 3 | https://www.gnu.org/licenses/gpl-3.0.txt | `3972dc9744f6499f0f9b2dbf76696f2ae7ad8af9b23dde66d6af86c9dfb36986` |
| `LGPL-2.0.txt` | GNU Library GPL version 2 | https://www.gnu.org/licenses/old-licenses/lgpl-2.0.txt | `cc535c21133c895b56b374c8a1dc1eb948d99003ed2b47372069456b62f42b24` |
| `LGPL-2.1.txt` | GNU LGPL version 2.1 | https://www.gnu.org/licenses/old-licenses/lgpl-2.1.txt | `20e50fe7aae3e56378ebf0417d9de904f55a0e61e4df315333e632a4d3555d95` |
| `LGPL-3.0.txt` | GNU LGPL version 3 | https://www.gnu.org/licenses/lgpl-3.0.txt | `e3a994d82e644b03a792a930f574002658412f62407f5fee083f2555c5f23118` |
| `MPL-1.1.txt` | Mozilla Public License 1.1 | https://www.mozilla.org/media/MPL/1.1/index.txt | `f849fc26a7a99981611a3a370e83078deb617d12a45776d6c4cada4d338be469` |
| `MPL-2.0.txt` | Mozilla Public License 2.0 | https://www.mozilla.org/media/MPL/2.0/index.txt | `3f3d9e0024b1921b067d6f7f88deb4a60cbe7a78e76c64e3f1d7fc3b779b9d04` |
| `WTFPL.txt` | WTFPL version 2 | http://www.wtfpl.net/txt/copying/ | `0356258391e190dc1d44ea01565cfe627fe44e27dad693a0a54c2483a7b223e5` |
| `FTL.txt` | FreeType License | https://gitlab.freedesktop.org/freetype/freetype/-/raw/VER-2-14-3/docs/FTL.TXT | `5a5ee54c5001bbad1cdc1a57cc3dd4c42199b2da09d39c7ee41fab002d02967f` |
| `GCC-exception-3.1.txt` | GCC Runtime Library Exception 3.1 | `COPYING.RUNTIME` of GCC 15.2.0: https://raw.githubusercontent.com/gcc-mirror/gcc/releases/gcc-15.2.0/COPYING.RUNTIME (GitHub mirror of gcc.gnu.org's repository) | `9d6b43ce4d8de0c878bf16b54d8e7a10d9bd42b75178153e3af6a815bdc90f74` |

The Apache License 2.0 text is `LICENSE` at the repository root
(`/licenses/LICENSE` in the image).

## Notices kept in the repository

`notices/<origin>/` (`/licenses/texts/notices/<origin>/` in the image)
holds notices that exist only in the source files of a package whose
licence text is its own notice and whose upstream archives contain no
licence, notice or patent file. `scripts/image-sources.sh` fails a release
when such a package has neither. Each file is taken from the upstream
archive the package's recipe references, and its first line names that
version (`… of <origin> <version>:`). When the image has another version
of the package, `scripts/image-licenses.sh` reports it during the image
build: a release build fails before it pushes anything, and so does the
end-to-end test in CI. The files are then made again from that version
([below](#another-version-of-a-package-with-kept-notices)).

| File | Package | Content | Check |
|---|---|---|---|
| `notices/libdrm/<library>.txt`, one for each library the package installs (`libdrm.txt` for `libdrm.so.2`) | libdrm 2.4.134 | the copyright lines and licence texts in the leading comments of the library's sources and of the libdrm headers they include, each kept once; the file lists those sources | regenerate, below |
| `notices/ca-certificates/c_rehash.c.txt` | ca-certificates 20261020 | after the version line, `c_rehash.c`, lines 1-9: the MIT part of its `MPL-2.0 AND MIT` | sha256 of all but the first line `da2e8555dd3d2e44a809b61d18f220b523dbc894625d06ec1bfc4a3e19b37299` |

The image installs `ca-certificates-bundle`, the certificates; `c_rehash`
is in the `ca-certificates` package, which it does not install. Check the
excerpt with
`curl -sSL https://gitlab.alpinelinux.org/alpine/ca-certificates/-/archive/20261020/ca-certificates-20261020.tar.bz2 | tar -xjO ca-certificates-20261020/c_rehash.c | sed -n 1,9p | sha256sum`
and `sed 1d notices/ca-certificates/c_rehash.c.txt | sha256sum`.

### Another version of a package with kept notices

`apk upgrade` in the Dockerfile installs the versions Alpine publishes,
without a change to this repository. When the message names a version
`<new>` of `<origin>`:

1. Build the image with the default gate, which only warns:
   `docker build -t rdeststream-server:notices .`. Its
   `/licenses/alpine-packages.tsv`
   (`docker run --rm --entrypoint cat rdeststream-server:notices /licenses/alpine-packages.tsv`)
   gives, for the packages of `<origin>`, the aports commit and
   repository. The recipe,
   `https://gitlab.alpinelinux.org/alpine/aports/-/raw/<commit>/<repository>/<origin>/APKBUILD`,
   names the upstream archive in `source=` and its checksum in
   `sha512sums=`. Download it and compare it with that checksum.
2. Make the files again from that archive:
   - ca-certificates: compare lines 1-9 of `c_rehash.c` with
     `sed 1d notices/ca-certificates/c_rehash.c.txt`. If they still hold
     the whole MIT notice, keep them; if the notice moved or changed, take
     the lines it now has and name them in the first line. Set `<new>` in
     the first line, then the version, the sha256 and the URL in the table
     and the check command above.
   - libdrm: measure the source lists on `<new>` and write each file with
     `notices.awk` and `ver=<new>`, as described under [libdrm](#libdrm);
     `docker run --rm --entrypoint apk rdeststream-server:notices info -L libdrm`
     lists the libraries, one file each. Compare with
     `git diff licenses/notices/libdrm/`: libraries, sources, copyright
     lines and licence texts that came or went. A licence text other than
     the MIT-style ones and the `GPL-2.0 WITH Linux-syscall-note` of
     `etnaviv_drm.h` means that Alpine's `MIT` no longer describes the
     files: libdrm then needs an entry in `APK_CORRECTED` of
     `scripts/image-licenses.sh`. Then run the check below with
     `ver=<new>`, and set the version and the URL in the table and the
     check.
3. Build again with `--progress=plain`; it prints
   `image-licenses: <n> packages, licence check passed`. Then
   `docker image rm rdeststream-server:notices`.

For a release whose build failed on this, see
[RELEASING.md](../RELEASING.md#after-a-failed-or-cancelled-run).

### libdrm

The libdrm package installs `libdrm.so.2` and nine libraries for GPU
drivers: `libdrm_amdgpu`, `_etnaviv`, `_exynos`, `_freedreno`, `_intel`,
`_nouveau`, `_omap`, `_radeon` and `_tegra`, plus `amdgpu.ids`, a data file
without a notice. The sources a file lists are the files of the libdrm tree
that gcc reads for that library: run `meson setup` with the options of the
recipe, then each command of `compile_commands.json` with `-M -MG` in place
of `-MD -MQ … -MF … -o … -c`. Besides each library's own directory, they
include `libdrm_macros.h`, `util_math.h`, other shared headers and kernel
headers from `include/drm/`. `libdrm_etnaviv` includes
`etnaviv/etnaviv_drm.h`, which is `GPL-2.0 WITH Linux-syscall-note`; its
text is in `libdrm_etnaviv.txt`. Files without any notice are listed at the
end of a library's file. For another libdrm version, measure the lists on
it and write each file with
`awk -v so=<soname> -v ver=<version> -f notices.awk <sources>`; the check
below then takes that `ver`.

To check the files, unpack
https://gitlab.freedesktop.org/mesa/libdrm/-/archive/libdrm-2.4.134/libdrm-libdrm-2.4.134.tar.gz,
save the program below as `notices.awk`, and run in `libdrm-libdrm-2.4.134/`:

```sh
for f in <repository>/licenses/notices/libdrm/*.txt; do
  awk -v so="$(sed -n '1s/ .*//p' "$f")" -v ver=2.4.134 -f notices.awk \
    $(sed -n '/^Sources:$/,/^$/p' "$f" | sed '1d;$d') | cmp - "$f"
done
```

<details>
<summary><code>notices.awk</code></summary>

```awk
# awk -v so=SONAME -v ver=VERSION -f notices.awk FILE...: the copyright lines and licence
# texts in the leading comments of the files, each kept once.
BEGIN {
  print so " of libdrm " ver ": the copyright lines and licence texts in the"
  print "leading comments of the files below, each kept once. The files are the"
  print "sources of this library and the headers of the libdrm tree they include,"
  print "as gcc reads them with the meson options of Alpine's libdrm recipe."
  print ""
  print "Sources:"
  for (i = 1; i < ARGC; i++) print ARGV[i]
  print ""
}
function flush_text() {
  if (text != "") {
    sub(/\n+$/, "", text)
    if (!(text in seen_text)) { seen_text[text] = 1; texts[++nt] = text }
  }
  text = ""; intext = 0
}
function flush_cr() {
  if (cr != "" && !(cr in seen_cr)) { seen_cr[cr] = 1; crs[++nc] = cr }
  cr = ""
}
function line(l) {
  sub(/[ \t]+$/, "", l)
  if (intext) {
    if (l ~ /^Authors?:/) { flush_text(); return }
    text = text l "\n"; return
  }
  if (l ~ /^(SPDX-License-Identifier:|Permission |Redistribution and use|This program is free software|Licensed under)/) {
    flush_cr(); found = 1
    if (l ~ /^SPDX-License-Identifier:/) { text = l; flush_text(); return }
    intext = 1; text = l "\n"; return
  }
  if (l ~ /[Cc]opyright|©/) { flush_cr(); cr = l; found = 1; return }
  if (cr != "" && l ~ /^[Aa]ll [Rr]ights [Rr]eserved\.?$/) { cr = cr "\n" l; return }
  flush_cr()
}
FNR == 1 {
  if (NR > 1) end_file()
  done = 0; inblock = 0; found = 0; file = FILENAME; sub(/^\.\//, "", file)
}
done { next }
inblock {
  l = $0
  last = (l ~ /\*\//)
  sub(/\*\/.*$/, "", l)
  if (first) { star = (l ~ /^[ \t]*\*/); first = 0 }
  if (star) sub(/^[ \t]*\*[ \t]?/, "", l)
  line(l)
  if (last) { inblock = 0; flush_text(); flush_cr() }
  next
}
/^[ \t]*\/\*/ {
  l = $0; sub(/^[ \t]*\/\*+[ \t]?/, "", l)
  if (l ~ /\*\//) { sub(/[ \t]*\*\/.*$/, "", l); line(l); flush_text(); flush_cr(); next }
  inblock = 1; first = 1; line(l); next
}
/^[ \t]*\/\// { l = $0; sub(/^[ \t]*\/\/+[ \t]?/, "", l); line(l); next }
/^[ \t]*$/ { next }
{ done = 1; flush_text(); flush_cr() }
function end_file() {
  flush_text(); flush_cr()
  if (!found) none[++nn] = file
}
END {
  end_file()
  print "Copyright lines:"
  print ""
  for (i = 1; i <= nc; i++) print crs[i]
  for (i = 1; i <= nt; i++) { print ""; print "----"; print ""; print texts[i] }
  if (nn) {
    print ""; print "----"; print ""
    print "Without a copyright line or licence text in their leading comments:"
    for (i = 1; i <= nn; i++) print none[i]
  }
}
```

</details>

The texts are kept in the repository rather than downloaded during the
build, so that builds do not depend on these sites being reachable and every
image carries the same bytes. Check a file against its publisher with
`curl -sSL <url> | sha256sum`.
