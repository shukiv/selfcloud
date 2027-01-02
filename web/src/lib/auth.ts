// SPDX-License-Identifier: AGPL-3.0-or-later

import { configure, current, start, wipe } from "./offline/lifecycle";
import { api, ApiError } from './api';
import { beginSignOut, clearSession, endSignOut, setMe, setSignedIn, whenSignedOut } from './session';
import { applyBrand, type Brand } from './brand';
import type { Me, SignedIn, SignedInLink } from './types';
import { sharingMaxExpiryDays } from './sharing/api';
import { markSignedOut } from "./pwa/cacheState";
import { announceSignOut, purgeAllUnsaved } from "./code/unsaved";
import { setSignInInfo, type SignInInfo } from './outsideSignIn';
import { rememberFrame } from './frame';
import { writable } from './store';

export const publicUrl = writable('');

export interface Info {
  brand: Brand | null;
  passwordMinLength: number;
  // sharingMaxExpiryDays is the longest a share may run, in days; 0 for no cap.
  sharingMaxExpiryDays: number;
  // features is the list of optional features the server has on, by name (see lib/files/convert.ts).
  features: unknown;
  readerOrigin: string | null;
  // limits is the upload limits the server gives, or null when it gives none (the files page keeps its own default).
  limits: { max_chunk_size: number; max_file_size: number } | null;
  // signIn is what the installation says of sign-in: the outside sign-in page, the signed-out page, password sign-in.
  signIn: SignInInfo;
}

// loadInfo reads the installation's name, colours and password rule; it needs no sign-in. A missing
// or odd minimum falls back to 8, the server's floor. The sign-in settings are kept for the moves the
// interface makes itself (lib/outsideSignIn.ts); a missing or odd field falls back to its default.
export async function loadInfo(): Promise<Info> {
  const info = await api<{
    brand?: Brand;
    password_min_length?: unknown;
    sharing_max_expiry_days?: unknown;
    features?: unknown;
    offline_max_days?: number;
    reader_origin?: unknown;
    public_url?: unknown;
    limits?: { max_chunk_size: number; max_file_size: number };
    sign_in?: { external_url?: unknown; signed_out_url?: unknown; password?: unknown };
  }>('GET', '/api/v1/info', { noRedirect: true });
  await configure(Array.isArray(info.features) && info.features.includes('offline'), info.offline_max_days);
  const n = info.password_min_length;
  const min = typeof n === 'number' && Number.isInteger(n) && n >= 1 ? n : 8;
  const signIn: SignInInfo = {
    externalUrl: typeof info.sign_in?.external_url === 'string' ? info.sign_in.external_url : '',
    signedOutUrl: typeof info.sign_in?.signed_out_url === 'string' ? info.sign_in.signed_out_url : '',
    password: info.sign_in?.password !== false,
  };
  setSignInInfo(signIn);
  publicUrl.set(typeof info.public_url === 'string' ? info.public_url : '');
  return {
    brand: info.brand ?? null,
    passwordMinLength: min,
    sharingMaxExpiryDays: sharingMaxExpiryDays(info),
    features: info.features,
    readerOrigin: typeof info.reader_origin === 'string' ? info.reader_origin : null,
    limits: info.limits ?? null,
    signIn,
  };
}

// The last refreshBrand call that started: an answer is applied only if no later call has started, so an older read never lands
// after a newer one.
let brandReads = 0;

// refreshBrand reads the brand again and applies it, so a change made on the Settings page shows in this page's own sidebar and title
// at once. logoHash and iconHash are the hashes of the logo and the icon when they are in use: each stamps its picture's address, so
// a new picture is fetched again and the same one is not, on every refresh (decision 225 for the icon). A failed read leaves the brand
// as it is.
export async function refreshBrand(logoHash?: string, iconHash?: string): Promise<void> {
  const mine = ++brandReads;
  try {
    const { brand } = await loadInfo();
    if (brand === null || mine !== brandReads) return;
    const url = brand.logo_url;
    const stamped = logoHash && url && url.startsWith('/') ? `${url}${url.includes('?') ? '&' : '?'}v=${logoHash}` : url;
    const icon = brand.icon_url;
    const stampedIcon = iconHash && icon && icon.startsWith('/') ? `${icon}${icon.includes('?') ? '&' : '?'}v=${iconHash}` : icon;
    applyBrand({ ...brand, logo_url: stamped, icon_url: stampedIcon });
  } catch {
    // The page keeps the brand it has.
  }
}

// fetchMe reads the signed-in user, or null when nobody is signed in (a 401). Every other failure is thrown. It starts
// nothing: applyMe does, so the boot can send this read together with the installation read.
export async function fetchMe(): Promise<Me | null> {
  try {
    return await api<Me>('GET', '/api/v1/me', { noRedirect: true });
  } catch (err) {
    if (err instanceof ApiError && err.status === 401) {
      clearSession();
      return null;
    }
    throw err;
  }
}

// applyMe takes up a user fetchMe read: the offline copies start, the page keeps the user, and a frame session's origins are
// kept.
export async function applyMe(me: Me): Promise<void> {
  await start(me);
  setMe(me);
  // A frame session names the origins that may frame the account's pages; the page keeps them for the moves
  // and the messages of the frame's rules (decision 214).
  if (me.frame === true) rememberFrame(me.frame_origins ?? []);
}

// loadMe answers the signed-in user, or null when nobody is signed in.
export async function loadMe(): Promise<Me | null> {
  const me = await fetchMe();
  if (me) await applyMe(me);
  return me;
}

// SignInAnswer is the session, or, while the email's cap on failed sign-ins is spent from a browser this server does not
// know, the confirmation (sec2, decision 86): the browser must be confirmed by a link mailed to the person.
export type SignInAnswer = SignedIn | { confirm: 'email' };

// isConfirmByEmail reports whether a sign-in answer waits for the browser to be confirmed by email.
export function isConfirmByEmail(answer: SignInAnswer): answer is { confirm: 'email' } {
  return 'confirm' in answer;
}

// signIn checks the password. remember is the "Keep me signed in" box (decision 75): false makes a session the browser
// does not keep. Left out, the session is kept, as API clients have always had it.
export async function signIn(email: string, password: string, account?: string, remember?: boolean): Promise<SignInAnswer> {
  await whenSignedOut();
  const body: Record<string, string | boolean> = { email, password };
  if (account) body.account = account;
  if (remember !== undefined) body.remember = remember;
  return api<SignInAnswer>('POST', '/api/v1/auth/login', { body, noRedirect: true });
}

// confirmDevice redeems a device confirmation link in the browser that asked for it, and signs that browser in.
export async function confirmDevice(token: string): Promise<SignedIn> {
  await whenSignedOut();
  return api<SignedIn>('POST', '/api/v1/auth/device-confirm', { body: { token }, noRedirect: true });
}

// establish stores a new session from a sign-in answer, then loads the account around it.
export async function establish(signed: SignedIn): Promise<void> {
  if (current() && current()?.userId !== signed.user.id) await wipe();
  setSignedIn(signed);
  await loadMe();
}

// verifyAccount sets the password and signs the account in. confirm is sent only when true: it accepts the switch from a
// browser signed in as another person (decision 74).
export async function verifyAccount(token: string, password: string, confirm = false): Promise<SignedIn> {
  await whenSignedOut();
  const body = confirm ? { token, password, confirm: true } : { token, password };
  return api<SignedIn>('POST', '/api/v1/auth/verify', { body, noRedirect: true });
}

// confirmEmailChange confirms a user's new address with the token its link carries (decision 89). It signs no one in.
export function confirmEmailChange(token: string): Promise<unknown> {
  return api<unknown>('POST', '/api/v1/auth/email-change/confirm', { body: { token }, noRedirect: true });
}

// signInWithLink redeems a sign-in link: the server starts a session and answers the path to open. confirm
// is sent only when true: it accepts the switch to the link's user from a browser signed in as another.
export async function signInWithLink(token: string, confirm = false): Promise<SignedInLink> {
  await whenSignedOut();
  const body = confirm ? { token, confirm: true } : { token };
  return api<SignedInLink>('POST', '/api/v1/auth/sign-in-link', { body, noRedirect: true });
}

// resetPassword chooses the password and signs the person in. confirm is sent only when true, as verifyAccount's is.
export async function resetPassword(token: string, password: string, confirm = false): Promise<SignedIn> {
  await whenSignedOut();
  const body = confirm ? { token, password, confirm: true } : { token, password };
  return api<SignedIn>('POST', '/api/v1/auth/password/reset', { body, noRedirect: true });
}

export function forgotPassword(email: string): Promise<void> {
  return api<void>('POST', '/api/v1/auth/password/forgot', { body: { email }, noRedirect: true });
}

export function changePassword(current: string, next: string): Promise<void> {
  return api<void>('POST', '/api/v1/me/password', {
    body: { current_password: current, new_password: next },
  });
}

export function setLocale(locale: string): Promise<Me> {
  return api<Me>('PATCH', '/api/v1/me', { body: { locale } });
}

// A stalled logout must release the guard so the page can make requests and the person can try again.
export const SIGN_OUT_TIMEOUT_MS = 10_000;

export class SignOutFailedError extends Error {
  readonly offline: boolean;

  constructor() {
    super('Sign-out failed');
    this.name = 'SignOutFailedError';
    this.offline = navigator.onLine === false;
  }
}

// Only the server can end the session held by the HttpOnly cookie (decision 289).
async function endServerSession(): Promise<void> {
  const ctl = new AbortController();
  const timer = setTimeout(() => ctl.abort(), SIGN_OUT_TIMEOUT_MS);
  try {
    await api<void>('POST', '/api/v1/auth/logout', {
      allowWhileSigningOut: true, noRedirect: true, signal: ctl.signal,
    });
  } catch (err) {
    // A lost answer may have ended the session already. The retry then gets a 401.
    if (!(err instanceof ApiError && err.status === 401)) throw new SignOutFailedError();
  } finally {
    clearTimeout(timer);
  }
}

export async function signOut(): Promise<void> {
  // Stop requests before logout. A late 401 would log a browser error and let api redirect the page
  // before sign-out picks its own destination (decision 228).
  beginSignOut();
  try {
    await endServerSession();
    await wipe();
    clearSession();
    // An explicit sign-out clears this tab's unsaved editor text for every person and tells other tabs to do the same.
    // The editor's watch ignores this sign-out, so it does not keep the text again (decision 133).
    purgeAllUnsaved();
    announceSignOut();
    // The app's caches go too, so a shared computer keeps no app files after sign-out (decision 65).
    await markSignedOut();
  } finally {
    endSignOut();
  }
}
