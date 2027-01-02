// SPDX-License-Identifier: AGPL-3.0-or-later

import { wipe } from "./offline/lifecycle";
import { get, writable } from './store';
import { clearShares } from './pwa/share';
import { markSignedIn } from './pwa/cacheState';
import { noteSignedIn, watchSignOuts } from './code/unsaved';
import type { Account, Me, SignedIn, User } from './types';

export interface Session {
  user: User;
  account: Account | null;
  // csrf is kept in memory only. It is not in storage, so another page cannot read it.
  csrf: string;
  // publicLinks is the account's switch for links that anyone can open.
  publicLinks: boolean;
  // emailProved: the person has proved their address. accountExternalSharing: the account's switch for sharing
  // with people in other accounts. Both are off until the account is read.
  emailProved?: boolean;
  accountExternalSharing?: boolean;
  // mustChange: the person must change the password before the app opens (every route answers so).
  mustChange?: boolean;
  // impersonation is set while an installation admin is signed in as this person, until endsAt (RFC 3339).
  impersonation?: { endsAt: string } | null;
  // tenantAccess and mailConfigured are the installation admin's switches; they are set for an admin's session only.
  tenantAccess?: boolean;
  mailConfigured?: boolean;
}

export const session = writable<Session | null>(null);

// Another tab's explicit sign-out drops this tab's unsaved editor text (decision 133). The watch runs for the life of the tab, since the
// text a tab kept waits in it whether or not the editor is open.
watchSignOuts(() => void wipe());

// flash is a one-line notice shown on the next page, such as "password changed".
export const flash = writable<string | null>(null);

export function currentCsrf(): string | null {
  return get(session)?.csrf ?? null;
}

export function setSignedIn(s: SignedIn): void {
  // A person who signs in may use the app's caches again (decision 65).
  void markSignedIn();
  // The shares a page holds belong to the person who took them. A different person who signs in over a signed-in one gets none
  // of them; a sign-in from the signed-out state keeps them, since that is how a share opened while signed out reaches its page. That
  // exception is bounded by the five-minute time-box of share.ts, and the files go to whoever signs in next on this tab, so the
  // person at the device who shared is expected to be the one who signs in (decision 82).
  const before = get(session);
  if (before !== null && before.user.id !== s.user.id) clearShares();
  session.set({ user: s.user, account: null, csrf: s.csrf_token, publicLinks: false });
  // Unsaved editor text kept for another person is dropped before anything is shown (decision 133). A sign-in lets this tab keep text again.
  noteSignedIn(s.user.id);
}

export function setMe(me: Me): void {
  // A change of person, or the start or end of viewing as another person, drops the shares the page holds (decision 82).
  const before = get(session);
  if (before !== null && (before.user.id !== me.user.id || (before.impersonation != null) !== (me.impersonation != null))) {
    clearShares();
  }
  session.set({
    user: me.user,
    account: me.account,
    csrf: me.csrf_token,
    publicLinks: me.public_links === true,
    mustChange: me.must_change_password === true,
    impersonation: me.impersonation ? { endsAt: me.impersonation.ends_at } : null,
    tenantAccess: me.tenant_access === true,
    mailConfigured: me.mail_configured === true,
    emailProved: me.email_proved === true,
    accountExternalSharing: me.account_external_sharing === true,
  });
  noteSignedIn(me.user.id);
}

// forcePasswordChange records that the person must change the password. A refused request says so, so the page
// goes to the change-password page at once.
export function forcePasswordChange(): void {
  const s = get(session);
  if (s) session.set({ ...s, mustChange: true });
}

// sessionKey names the session a request was made under: its person and its CSRF token. It is '' with no session.
// A change of person or of token (a sign-out, then a sign-in) gives a new key.
export function sessionKey(s: Session | null): string {
  return s ? `${s.user.id}\n${s.csrf}` : '';
}

// sessionChanged starts watching the session. The function it returns reports whether the session has since ended
// or changed (a sign-out, or a sign-in as someone else, or with a new token). A page's async load checks it after each
// await, so it never sends a request under a session that has gone.
export function sessionChanged(): () => boolean {
  const started = sessionKey(get(session));
  return () => sessionKey(get(session)) !== started;
}

// ending counts the sign-outs under way. The session is still set while a sign-out call is in flight, so a request a
// page starts then would be sent under a session the server is ending, and be answered 401. api refuses those requests
// while the count is above zero, except the sign-out call itself. A counter, not a flag: two sign-outs overlap, and
// the first to finish must not clear the second's guard.
let ending = 0;

// requests are the calls api has on their way. A request sent just before a sign-out could be answered after the server
// ended the session, with a 401 the browser reports as an error; the sign-out aborts them before its own call goes out.
const requests = new Set<AbortController>();

// trackRequest records a call on its way, and returns the function that forgets it once it is answered.
export function trackRequest(c: AbortController): () => void {
  requests.add(c);
  return () => {
    requests.delete(c);
  };
}

export function beginSignOut(): void {
  ending++;
  for (const c of requests) c.abort();
  requests.clear();
}

// signedOutWaiters are the sign-ins that wait for the sign-outs under way to end.
const signedOutWaiters = new Set<() => void>();

// A browser that never finishes clearing its caches must not leave a sign-in waiting with no answer.
export const SIGN_IN_WAIT_MS = 10_000;

export function endSignOut(): void {
  ending = Math.max(0, ending - 1);
  if (ending > 0) return;
  for (const go of signedOutWaiters) go();
}

// whenSignedOut resolves at once when no sign-out is under way, else when the last one ends or after SIGN_IN_WAIT_MS. A call
// that starts a new session awaits it: the sign-in page shows before the sign-out has cleared the app's caches, and api
// refuses every request until then, as it still does for a call that goes on at the limit.
export function whenSignedOut(): Promise<void> {
  if (ending === 0) return Promise.resolve();
  return new Promise((resolve) => {
    const go = () => {
      clearTimeout(timer);
      signedOutWaiters.delete(go);
      resolve();
    };
    const timer = setTimeout(go, SIGN_IN_WAIT_MS);
    signedOutWaiters.add(go);
  });
}

export function signingOut(): boolean {
  return ending > 0;
}

export function clearSession(): void {
  // A sign-out, or a session the server ended, drops every share the page holds (decision 82). The app's signed-out
  // page is the same tab, with no reload, so this module state has to be cleared here. Only a session that existed is ended: a
  // signed-out page's own first check is answered 401 with no session to end, and it must not drop the share it was sent (the
  // share's files are still in the worker then; decision 82).
  if (get(session) !== null) clearShares();
  session.set(null);
}

// isAdmin is true for an installation admin, which has no account of its own.
export function isAdmin(user: User | undefined): boolean {
  return user?.role === 'admin';
}

// isOwner is true for an owner of the signed-in account.
export function isOwner(user: User | undefined): boolean {
  return user?.role === 'owner';
}
