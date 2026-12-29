// SPDX-License-Identifier: GPL-3.0-only
// Rate-limited human-verification watcher for the enrollment page.
// verify.proton.me cannot be framed here; the user opens it in a new tab.

export const MIN_INTERVAL_MS = 5000;
export const BACKOFF_MS = [5000, 8000, 12000, 18000];
export const MAX_AUTO_ATTEMPTS = 8;
export const WAITING_TEXT = 'Finish the check at verify.proton.me — we’ll check automatically when you return.';
export const CHECKING_TEXT = 'Checking verification…';
export const PENDING_TEXT = 'Waiting for Proton verification. We’ll keep checking automatically.';
export const FALLBACK_LABEL = 'Check verification again';

export function backoffDelay(pendingCount) {
    if (pendingCount <= 0) return MIN_INTERVAL_MS;
    return BACKOFF_MS[Math.min(pendingCount - 1, BACKOFF_MS.length - 1)];
}

export function createHumanVerify(env) {
    const link = env.link;
    const button = env.button;
    const wait = env.wait;
    const doc = env.document;
    const win = env.window;
    const now = env.now || (() => Date.now());
    const delay = env.delay || ((fn, ms) => setTimeout(fn, ms));
    const cancel = env.cancel || (id => clearTimeout(id));
    const isActive = env.isActive;
    const verify = env.verify;
    const persistOpened = env.persistOpened || (() => {});

    let opened = false;
    let pendingCount = 0;
    let autoAttempts = 0;
    let lastAt = null;
    let inFlight = null;
    let pollTimer = null;
    let coolTimer = null;
    let tickTimer = null;
    let active = false;
    let listening = false;

    const remaining = () => {
        if (lastAt == null) return 0;
        return Math.max(0, lastAt + Math.max(MIN_INTERVAL_MS, backoffDelay(pendingCount)) - now());
    };
    const clearTimer = key => {
        if (key === 'poll' && pollTimer != null) { cancel(pollTimer); pollTimer = null; }
        if (key === 'cool' && coolTimer != null) { cancel(coolTimer); coolTimer = null; }
        if (key === 'tick' && tickTimer != null) { cancel(tickTimer); tickTimer = null; }
    };
    const clearTimers = () => {
        clearTimer('poll');
        clearTimer('cool');
        clearTimer('tick');
    };
    const setWait = text => {
        wait.hidden = !text;
        wait.textContent = text || '';
    };
    const paintFallback = () => {
        const show = opened && pendingCount > 0;
        button.hidden = !show;
        if (!show) {
            button.disabled = true;
            button.textContent = FALLBACK_LABEL;
            return;
        }
        const waitMs = remaining();
        if (inFlight) {
            button.disabled = true;
            button.textContent = CHECKING_TEXT;
            return;
        }
        if (waitMs > 0) {
            button.disabled = true;
            button.textContent = 'Check again in ' + Math.ceil(waitMs / 1000) + 's';
            return;
        }
        button.disabled = false;
        button.textContent = FALLBACK_LABEL;
    };
    const scheduleTick = () => {
        clearTimer('tick');
        if (!active || button.hidden || remaining() <= 0) return;
        tickTimer = delay(() => {
            tickTimer = null;
            paintFallback();
            scheduleTick();
        }, 250);
    };
    const schedulePoll = () => {
        clearTimer('poll');
        if (!active || !opened || autoAttempts >= MAX_AUTO_ATTEMPTS) return;
        if (doc.visibilityState === 'hidden') return;
        const waitMs = lastAt == null ? MIN_INTERVAL_MS : remaining();
        pollTimer = delay(() => {
            pollTimer = null;
            return request('auto');
        }, Math.max(waitMs, 0));
    };
    const scheduleReturn = () => {
        clearTimer('cool');
        const waitMs = remaining();
        if (waitMs <= 0) {
            request('return');
            return;
        }
        coolTimer = delay(() => {
            coolTimer = null;
            if (doc.visibilityState === 'visible') return request('return');
        }, waitMs);
    };
    async function request(kind) {
        if (!active || !opened || !isActive()) return;
        if (inFlight) return inFlight;
        if (remaining() > 0) {
            paintFallback();
            scheduleTick();
            if (kind !== 'manual') schedulePoll();
            return;
        }
        if (kind === 'auto' && autoAttempts >= MAX_AUTO_ATTEMPTS) return;
        inFlight = (async () => {
            lastAt = now();
            setWait(CHECKING_TEXT);
            paintFallback();
            try {
                const result = await verify();
                if (!active) return result;
                if (result === 'pending') {
                    pendingCount += 1;
                    if (kind === 'auto' || kind === 'return') autoAttempts += 1;
                    setWait(PENDING_TEXT);
                    paintFallback();
                    scheduleTick();
                    schedulePoll();
                    return result;
                }
                stop();
                return result;
            } catch {
                if (active) {
                    pendingCount = Math.max(pendingCount, 1);
                    setWait(PENDING_TEXT);
                    paintFallback();
                    scheduleTick();
                    schedulePoll();
                }
                return 'pending';
            } finally {
                inFlight = null;
                if (active) {
                    paintFallback();
                    scheduleTick();
                }
            }
        })();
        return inFlight;
    }
    const onLink = () => {
        if (!active) return;
        opened = true;
        persistOpened(true);
        button.hidden = true;
        setWait(WAITING_TEXT);
        schedulePoll();
    };
    const onVisible = () => {
        if (!active || !opened) return;
        if (doc.visibilityState && doc.visibilityState !== 'visible') {
            clearTimer('poll');
            return;
        }
        scheduleReturn();
    };
    const onFocus = () => {
        if (!active || !opened) return;
        scheduleReturn();
    };
    const onManual = event => {
        if (event) event.preventDefault();
        request('manual');
    };
    const listen = () => {
        if (listening) return;
        listening = true;
        link.addEventListener('click', onLink);
        button.addEventListener('click', onManual);
        doc.addEventListener('visibilitychange', onVisible);
        win.addEventListener('focus', onFocus);
    };
    const unlisten = () => {
        if (!listening) return;
        listening = false;
        link.removeEventListener('click', onLink);
        button.removeEventListener('click', onManual);
        doc.removeEventListener('visibilitychange', onVisible);
        win.removeEventListener('focus', onFocus);
    };
    function enter(restoreOpened) {
        const first = !active;
        active = true;
        listen();
        if (restoreOpened) opened = true;
        if (opened) {
            persistOpened(true);
            setWait(pendingCount ? PENDING_TEXT : WAITING_TEXT);
            paintFallback();
            scheduleTick();
            if (doc.visibilityState !== 'hidden') {
                if (first && restoreOpened) scheduleReturn();
                else schedulePoll();
            }
        } else {
            button.hidden = true;
            button.disabled = true;
            setWait('');
        }
    }
    function stop() {
        active = false;
        opened = false;
        pendingCount = 0;
        autoAttempts = 0;
        lastAt = null;
        inFlight = null;
        clearTimers();
        unlisten();
        persistOpened(false);
        button.hidden = true;
        button.disabled = true;
        button.textContent = FALLBACK_LABEL;
        setWait('');
    }
    function snapshot() {
        return {
            opened, pendingCount, autoAttempts, lastAt,
            inFlight: !!inFlight, active,
            pollTimer: pollTimer != null, coolTimer: coolTimer != null
        };
    }
    return { enter, stop, request, snapshot, remaining, opened: () => opened };
}
