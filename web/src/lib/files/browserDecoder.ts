// SPDX-License-Identifier: AGPL-3.0-or-later

import { writable } from "../store";

// BROWSER_DECODER_FEATURE is the name the server gives the in-browser decoder (decision 269) in /api/v1/info. It is kept
// apart from decoderFrame.ts, so the boot reads it without loading the player's code.
export const BROWSER_DECODER_FEATURE = "browser_decoder";

// browserDecoderEnabled stays false until /api/v1/info says the server offers the decoder frame. While it is false the
// player never makes a frame, and a format the browser cannot play shows the player's message.
export const browserDecoderEnabled = writable(false);

// PHONE_PLAY_KEY keeps a phone's Play on the player's decoder prompt for this tab, so the prompt shows before the tab's
// first frame only. A storage that refuses keeps nothing: the prompt asks again.
const PHONE_PLAY_KEY = "selfcloud.decoderPlay";

export function phoneSaidPlay(): boolean {
  try {
    return window.sessionStorage.getItem(PHONE_PLAY_KEY) === "1";
  } catch {
    return false;
  }
}

export function rememberPhonePlay(): void {
  try {
    window.sessionStorage.setItem(PHONE_PLAY_KEY, "1");
  } catch {
    // A storage that refuses keeps nothing: the next frame asks again.
  }
}
