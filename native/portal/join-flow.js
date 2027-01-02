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
    proof: 'Sign-in did not finish. Check the password and try again.',
    verify: 'Sign-in could not continue. Confirm the invited address to start again.',
    password: 'Incorrect Proton password — double-check you\'re using your Proton account login password and try again.',
    publish: 'Could not finish connecting this account. Try Approve again. If it keeps failing, contact the server operator.',
    used: 'This account has already been connected. This link cannot reveal or replace its credentials.',
    recover: 'Ask the server operator for a private reissue link. Open that link, sign in, and confirm before a phone password is replaced. Other devices stay connected.',
    reissue_expired: 'This reissue link has expired or was already used. Ask the server operator for a new private reissue link.',
    reissue_confirm: 'Confirm that the current phone password will stop working. Other devices, pairing and sync history stay unchanged.'
};

export function noticeForApprove(response) {
    if (!response || response.step !== 'approve' || !response.retry) return null;
    return JOIN_MESSAGES.publish;
}

export function joinCode(value) {
    const n = Number(value);
    return Number.isInteger(n) && n > 0 && n < 1000000 ? n : 0;
}

export function noticeForRetry(response) {
    if (!response || response.step !== 'begin' || !response.retry) return null;
    const code = joinCode(response.proton_code);
    const http = joinCode(response.http_status);
    if (code === 8002) {
        return JOIN_MESSAGES.password;
    }
    if (code === 10001 || code === 2001) {
        return `Proton's sign-in session expired while verifying (code ${code}). Confirm the address to try again.`;
    }
    if (code === 12087) {
        return 'Proton did not accept the verification token (code 12087). Start again and open the fresh verification link.';
    }
    if (http === 429 || code === 429) {
        return 'Proton rate-limited sign-in attempts (HTTP 429). Wait a minute and try again.';
    }
    if (code || http) {
        return `Sign-in could not continue (Proton code ${code} / HTTP ${http}). Confirm the invited address to start again.`;
    }
    return response.reason === 'verify' ? JOIN_MESSAGES.verify : JOIN_MESSAGES.proof;
}

export function parseInvite(hash) {
    const reissue = /^#(family-[a-f0-9]{16})\.reissue\.([a-f0-9]{64})$/.exec(hash || '');
    if (reissue) return {label: reissue[1], ticket: reissue[2], address: '', reissue: true};
    const match = /^#(family-[a-f0-9]{16})\.([a-f0-9]{64})(?:\.([A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+))?$/.exec(hash || '');
    if (!match) return null;
    let address = '';
    if (match[3]) {
        try { address = decodeURIComponent(match[3]); } catch { address = match[3]; }
    }
    return {label: match[1], ticket: match[2], address, reissue: false};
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

export function persistPayload({label, ticket, nonce, address, step, verifyOpened, reissue}) {
    const data = {label, ticket, address, step, verifyOpened: verifyOpened === true, reissue: reissue === true};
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
            verifyOpened: false,
            reissue: fromHash.reissue === true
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
        verifyOpened: saved.verifyOpened === true,
        reissue: saved.reissue === true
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
                if (joinCode(response.proton_code) === 8002) {
                    return {screen: 'sign', notice: noticeForRetry(response), restart: true};
                }
                return {screen: 'welcome', notice: noticeForRetry(response)};
            }
            if (response && response.step === 'proof') {
                nonce = liveNonce(response.nonce);
                return {screen: 'sign'};
            }
            const approveNotice = noticeForApprove(response);
            if (approveNotice) return {screen: 'choices', notice: approveNotice};
            return {screen: response && response.step};
        }
    };
}
