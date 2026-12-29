// SPDX-License-Identifier: GPL-3.0-only
// Enrollment request, storage, and begin-failure helpers. Kept free of DOM
// and crypto so the portal tests can exercise recovery without a browser.

export const STORE_KEY = 'protonsync-join';

export const JOIN_MESSAGES = {
    invalid_link: 'This invitation link has expired or been replaced by a newer email. Open your latest invitation.',
    address: 'That email address doesn\'t match this invitation. Check the address and try again.',
    attempts: 'Too many sign-in attempts. Wait a moment or open your invitation again.',
    begin: 'Could not start sign-in. Confirm the invited address and try again.',
    expired: 'This sign-in timed out. Confirm the invited address to start again.',
    proof: 'Sign-in did not finish. Check the password and try again.'
};

export function parseInvite(hash) {
    const match = /^#(family-[a-f0-9]{16})\.([a-f0-9]{64})(?:\.([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+))?$/.exec(hash || '');
    if (!match) return null;
    let address = '';
    if (match[3]) {
        try { address = decodeURIComponent(match[3]); } catch { address = match[3]; }
    }
    return {label: match[1], ticket: match[2], address};
}

export function liveNonce(value) {
    return typeof value === 'string' && value !== '' ? value : undefined;
}

export function requestBody(action, ticket, nonce, fields = {}) {
    const body = {...fields, action, ticket};
    delete body.nonce;
    if (action !== 'begin') {
        const live = liveNonce(nonce);
        if (live) body.nonce = live;
    }
    return body;
}

export function persistPayload({label, ticket, nonce, address, step, verifyOpened}) {
    const data = {label, ticket, address, step, verifyOpened: verifyOpened === true};
    const live = liveNonce(nonce);
    if (live) data.nonce = live;
    return data;
}

export function readStore(storage) {
    try { return JSON.parse(storage.getItem(STORE_KEY) || 'null'); } catch { return null; }
}

export function writeStore(storage, data) {
    try { storage.setItem(STORE_KEY, JSON.stringify(data)); } catch { /* private mode */ }
}

export function dropStore(storage) {
    try { storage.removeItem(STORE_KEY); } catch { /* ignore */ }
}

export function loadJoinState(hash, storage) {
    const fromHash = parseInvite(hash);
    if (fromHash) {
        dropStore(storage);
        return {
            fromHash: true,
            label: fromHash.label,
            ticket: fromHash.ticket,
            address: fromHash.address || '',
            nonce: undefined,
            step: 'welcome',
            verifyOpened: false
        };
    }
    const saved = readStore(storage) || {};
    return {
        fromHash: false,
        label: saved.label,
        ticket: saved.ticket,
        address: saved.address || '',
        nonce: liveNonce(saved.nonce),
        step: saved.step || 'welcome',
        verifyOpened: saved.verifyOpened === true
    };
}

export function noticeForBegin(response) {
    if (!response || !response.step) return null;
    if (response.step === 'invalid_link') return JOIN_MESSAGES.invalid_link;
    if (response.step === 'address') return JOIN_MESSAGES.address;
    if (response.step === 'attempts') return JOIN_MESSAGES.attempts;
    return null;
}

export function createJoinSession(initial = {}) {
    let ticket = initial.ticket;
    let nonce = liveNonce(initial.nonce);
    return {
        get ticket() { return ticket; },
        get nonce() { return nonce; },
        recover() { nonce = undefined; },
        close() { ticket = undefined; nonce = undefined; },
        persist(extra = {}) {
            return persistPayload({
                label: extra.label,
                ticket,
                nonce,
                address: extra.address || '',
                step: extra.step || 'welcome',
                verifyOpened: extra.verifyOpened
            });
        },
        send(action, fields = {}) {
            return requestBody(action, ticket, nonce, fields);
        },
        advance(response) {
            const beginNotice = noticeForBegin(response);
            if (beginNotice) {
                nonce = undefined;
                return {screen: 'welcome', notice: beginNotice};
            }
            if (response && response.step === 'expired' && !response.link) {
                nonce = undefined;
                return {screen: 'welcome', notice: JOIN_MESSAGES.expired};
            }
            if (response && response.step === 'begin' && response.retry) {
                nonce = undefined;
                return {screen: 'welcome', notice: JOIN_MESSAGES.proof};
            }
            if (response && response.step === 'proof') {
                nonce = liveNonce(response.nonce);
                return {screen: 'sign'};
            }
            return {screen: response && response.step};
        }
    };
}
