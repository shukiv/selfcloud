# In-browser decoder: libmedia 1.4.0

This folder is the decoder that Selfcloud's sandboxed player frame loads, to play a video the browser cannot play itself
(decision 269 in `docs/design.md`). It holds the libmedia player (`umd/`), WebAssembly builds of FFmpeg's decoders
(`decode/`) and resampler (`resample/`), and libmedia's time-stretch and pitch filter (`stretchpitch/`).

## Built by Selfcloud

Selfcloud built these files itself, from forks pinned at these commits:

- libmedia: https://github.com/shukiv/libmedia, commit `b0f4c88bc48070e92c322704dd02a3436541dca8` (tag `v1.4.0` upstream)
- common: https://github.com/shukiv/common, commit `38a4caa8cd866429861300075ad0c698b0f3d196`
- cheap: https://github.com/shukiv/cheap, commit `fbcc38aaf6edd2053c37519189c3c6a314e9fa18`
- FFmpeg: https://github.com/shukiv/FFmpeg, commit `a216f26d6ed993bdc12d842cdab3f91bd0b31909`

The build script is Selfcloud's `scripts/build-libmedia.sh`, at commit `8145a2d7f9e13239ab85e9bcaad166799dc0ec8e` (branch
`wp1b-build`). It ran in two images, pinned by digest:

- `docker.io/emscripten/emsdk:3.1.67@sha256:2e5a1ae55cc0ef2d0c5d5c87deb4a74bea15c6ae03b2333d8aca02516671345b`
- `docker.io/library/node:22-bookworm@sha256:a9d1a8d55c021ed343f07bf360b214da01a663c00e1ea1ab925e64b296611a31`

`BUILDINFO` records the build: the images, the source commits, FFmpeg's configure lines and a comparison with npm's
prebuilt 1.4.0. `SHA256SUMS` lists the sha256 of every file the build wrote.

## Licences

- `decode/` (the twelve decoders) and `resample/resample-simd.wasm`: GPL-3.0-or-later. They are FFmpeg, built with
  `--enable-gpl --enable-version3`. The text is in `COPYING.GPLv3`.
- `stretchpitch/stretchpitch-simd.wasm`: SoundTouch, LGPL-2.1-or-later, Copyright (c) Olli Parviainen (text in
  `COPYING.LGPLv2.1`), with libmedia's C++ code, LGPL-3.0-or-later (text in `COPYING.LGPLv3`).
- `umd/` (the libmedia player's JavaScript): LGPL-3.0-or-later, text in `COPYING.LGPLv3`. It bundles assjs 0.1.4: MIT,
  Copyright (c) 2014 weizhenye, text in `LICENSE.assjs`.

The LGPL-3.0 adds permissions to the GPL-3.0, whose text is in `COPYING.GPLv3`.

## Rebuild

Check out the Selfcloud commit above and run `scripts/build-libmedia.sh`. It needs Docker. It writes the files of this
folder, `BUILDINFO` and `SHA256SUMS` included. In this folder, `sha256sum -c SHA256SUMS` checks the files against the
manifest.

## Served as separate files

The server sends these files unmodified, each as a file of its own under `/player/lm-1.4.0/`. They are never merged into
the app's own bundle. So an operator can replace them with their own build, modified or not (LGPL-3.0 §4(d)(0)): put the
new files and their `SHA256SUMS` here and build Selfcloud again. `npm run check` in `web/` fails if this folder holds
anything other than the files `SHA256SUMS` lists, this file and the licence texts.
