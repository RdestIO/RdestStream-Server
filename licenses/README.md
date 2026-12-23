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

The texts are kept in the repository rather than downloaded during the
build, so that builds do not depend on these sites being reachable and every
image carries the same bytes. Check a file against its publisher with
`curl -sSL <url> | sha256sum`.
