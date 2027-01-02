// Behavioral checks for enrollment begin payloads, invite restore, and errors.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {
    JOIN_MESSAGES, STORE_KEY, createJoinSession, liveNonce, loadJoinState,
    noticeForApprove, noticeForBegin, noticeForRetry, parseInvite, persistPayload, requestBody
} from './join-flow.js';

const root = join(dirname(fileURLToPath(import.meta.url)));
const js = readFileSync(join(root, 'join.js'), 'utf8');
const flow = readFileSync(join(root, 'join-flow.js'), 'utf8');

const LABEL = 'family-0123456789abcdef';
const TICKET = 'a'.repeat(64);
const NONCE = 'b'.repeat(64);
const ADDRESS = 'member@example.invalid';

function memoryStorage(initial) {
    const data = new Map();
    if (initial !== undefined) data.set(STORE_KEY, typeof initial === 'string' ? initial : JSON.stringify(initial));
    return {
        getItem(key) { return data.has(key) ? data.get(key) : null; },
        setItem(key, value) { data.set(key, String(value)); },
        removeItem(key) { data.delete(key); },
        snapshot() { return data.has(STORE_KEY) ? data.get(STORE_KEY) : null; }
    };
}

function assertNoNonce(body, label) {
    assert.equal(Object.prototype.hasOwnProperty.call(body, 'nonce'), false, label);
    assert.equal(JSON.stringify(body).includes('"nonce"'), false, label);
}

let passed = 0;
function test(name, fn) {
    fn();
    passed++;
    console.log('ok', name);
}

test('begin never includes a nonce key', () => {
    assertNoNonce(requestBody('begin', TICKET, undefined, {address: ADDRESS}), 'fresh begin');
    assertNoNonce(requestBody('begin', TICKET, null, {address: ADDRESS}), 'null nonce');
    assertNoNonce(requestBody('begin', TICKET, NONCE, {address: ADDRESS}), 'live nonce still omitted on begin');
    assertNoNonce(requestBody('begin', TICKET, NONCE, {address: ADDRESS, nonce: null}), 'fields cannot reintroduce nonce');
    const resume = requestBody('resume', TICKET, NONCE);
    assert.equal(resume.nonce, NONCE);
    assertNoNonce(requestBody('resume', TICKET, null), 'resume omits empty nonce');
});

test('recover, expired, retry, close, and restored null nonce omit begin nonce', () => {
    const session = createJoinSession({ticket: TICKET, nonce: NONCE});
    session.recover();
    assert.equal(session.nonce, undefined);
    assertNoNonce(session.send('begin', {address: ADDRESS}), 'after recover');

    session.advance({step: 'proof', nonce: NONCE});
    assert.equal(session.nonce, NONCE);
    const expired = session.advance({step: 'expired'});
    assert.equal(expired.notice, JOIN_MESSAGES.expired);
    assert.equal(session.nonce, undefined);
    assertNoNonce(session.send('begin', {address: ADDRESS}), 'after advance expired');

    session.advance({step: 'proof', nonce: NONCE});
    const retry = session.advance({step: 'begin', retry: true});
    assert.equal(retry.notice, JOIN_MESSAGES.proof);
    assert.equal(session.nonce, undefined);
    assertNoNonce(session.send('begin', {address: ADDRESS}), 'after advance begin retry');

    session.advance({step: 'proof', nonce: NONCE});
    session.close();
    assert.equal(session.nonce, undefined);
    assertNoNonce(requestBody('begin', TICKET, session.nonce, {address: ADDRESS}), 'after close');

    const restored = createJoinSession({ticket: TICKET, nonce: null});
    assert.equal(restored.nonce, undefined);
    assert.equal(liveNonce(null), undefined);
    assertNoNonce(restored.send('begin', {address: ADDRESS}), 'restored nonce null');
    const stored = persistPayload({label: LABEL, ticket: TICKET, nonce: null, address: ADDRESS, step: 'welcome'});
    assert.equal(Object.prototype.hasOwnProperty.call(stored, 'nonce'), false);
    assert.equal(JSON.stringify(stored).includes('"nonce":null'), false);
});

test('reissue hashes are distinct from invitation tickets', () => {
    const invite = parseInvite(`#${LABEL}.${TICKET}.${ADDRESS}`);
    assert.equal(invite.reissue, false);
    const recovery = parseInvite(`#${LABEL}.reissue.${TICKET}`);
    assert.equal(recovery.label, LABEL);
    assert.equal(recovery.ticket, TICKET);
    assert.equal(recovery.reissue, true);
    assert.equal(parseInvite(`#${LABEL}.${TICKET}.reissue`), null);
    const loaded = loadJoinState(`#${LABEL}.reissue.${TICKET}`, memoryStorage());
    assert.equal(loaded.reissue, true);
    const stored = persistPayload({label: LABEL, ticket: TICKET, nonce: NONCE, address: ADDRESS, step: 'reissue', reissue: true});
    assert.equal(stored.reissue, true);
    assert.match(JOIN_MESSAGES.used, /already been connected/);
    assert.match(JOIN_MESSAGES.recover, /private reissue link/);
    assert.match(js, /send\('reissue',\{confirm:true\}\)/);
    assert.match(js, /JOIN_MESSAGES\.used/);
    const html = readFileSync(join(root, 'index.html'), 'utf8');
    assert.match(html, /id="reissueConfirm"/);
    assert.match(html, /An old invitation cannot recover credentials/);
});

test('opening a fresh invite hash clears stale sessionStorage', () => {
    const storage = memoryStorage({
        label: 'family-ffffffffffffffff',
        ticket: 'c'.repeat(64),
        nonce: null,
        address: 'old@example.invalid',
        step: 'sign',
        verifyOpened: true
    });
    const loaded = loadJoinState(`#${LABEL}.${TICKET}.${ADDRESS}`, storage);
    assert.equal(storage.snapshot(), null);
    assert.equal(loaded.fromHash, true);
    assert.equal(loaded.label, LABEL);
    assert.equal(loaded.ticket, TICKET);
    assert.equal(loaded.address, ADDRESS);
    assert.equal(loaded.nonce, undefined);
    assert.equal(loaded.step, 'welcome');
    assert.equal(loaded.verifyOpened, false);

    const poisoned = memoryStorage({label: LABEL, ticket: TICKET, nonce: null, step: 'welcome'});
    const restored = loadJoinState('', poisoned);
    assert.equal(restored.fromHash, false);
    assert.equal(restored.nonce, undefined);
    const session = createJoinSession(restored);
    assertNoNonce(session.send('begin', {address: ADDRESS}), 'poisoned store restore');
});

test('distinct begin failures render specific messages', () => {
    assert.equal(noticeForBegin({step: 'invalid_link'}), JOIN_MESSAGES.invalid_link);
    assert.equal(noticeForBegin({step: 'address'}), JOIN_MESSAGES.address);
    assert.equal(noticeForBegin({step: 'attempts'}), JOIN_MESSAGES.attempts);
    assert.match(JOIN_MESSAGES.invalid_link, /expired or been replaced by a newer email/);
    assert.match(JOIN_MESSAGES.invalid_link, /Open your latest invitation/);
    assert.match(JOIN_MESSAGES.address, /doesn't match this invitation/);
    assert.match(JOIN_MESSAGES.attempts, /Too many sign-in attempts/);

    const session = createJoinSession({ticket: TICKET, nonce: NONCE});
    assert.equal(session.advance({step: 'invalid_link'}).notice, JOIN_MESSAGES.invalid_link);
    assert.equal(session.advance({step: 'address'}).notice, JOIN_MESSAGES.address);
    assert.equal(session.advance({step: 'attempts'}).notice, JOIN_MESSAGES.attempts);
    assert.equal(noticeForBegin({step: 'proof'}), null);
});

test('join.js wires the recovery helpers and never persists a null nonce', () => {
    assert.match(js, /from '\.\/join-flow\.js'/);
    assert.match(js, /requestBody\(action, ticket, nonce, fields\)/);
    assert.match(js, /loadJoinState\(location\.hash, sessionStorage\)/);
    assert.match(js, /noticeForBegin\(r\)/);
    assert.match(js, /noticeForRetry\(r\)/);
    assert.match(js, /noticeForApprove\(r\)/);
    assert.match(js, /nonce = undefined/);
    assert.equal(js.includes('nonce = null'), false);
    assert.equal(js.includes('ticket = nonce = null'), false);
    assert.equal(js.includes('JSON.stringify({action, ticket, nonce'), false);
    assert.equal(flow.includes('nonce: null'), false);
    assert.match(js, /JOIN_MESSAGES|noticeForBegin/);
});

test('auth retry codes render specific sanitized messages', () => {
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'verify', http_status: 422, proton_code: 8002}),
        JOIN_MESSAGES.password
    );
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'verify', http_status: 422, proton_code: 10001}),
        'Proton\'s sign-in session expired while verifying (code 10001). Confirm the address to try again.'
    );
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'verify', http_status: 422, proton_code: 2001}),
        'Proton\'s sign-in session expired while verifying (code 2001). Confirm the address to try again.'
    );
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'verify', http_status: 422, proton_code: 12087}),
        'Proton did not accept the verification token (code 12087). Start again and open the fresh verification link.'
    );
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'verify', http_status: 429, proton_code: 429}),
        'Proton rate-limited sign-in attempts (HTTP 429). Wait a minute and try again.'
    );
    assert.equal(
        noticeForRetry({step: 'begin', retry: true, reason: 'proof', http_status: 500, proton_code: 5003}),
        'Sign-in could not continue (Proton code 5003 / HTTP 500). Confirm the invited address to start again.'
    );
    assert.equal(noticeForRetry({step: 'begin', retry: true, reason: 'verify'}), JOIN_MESSAGES.verify);
    assert.equal(noticeForRetry({step: 'begin', retry: true}), JOIN_MESSAGES.proof);
    const session = createJoinSession({ticket: TICKET, nonce: NONCE});
    const shown = session.advance({step: 'begin', retry: true, reason: 'verify', http_status: 422, proton_code: 8002});
    assert.equal(shown.notice, JOIN_MESSAGES.password);
    assert.equal(shown.screen, 'sign');
    assert.equal(shown.restart, true);
    assert.equal(JSON.stringify(shown).includes(ADDRESS), false);
    assert.equal(noticeForRetry({step: 'proof'}), null);
    assert.match(JOIN_MESSAGES.password, /Incorrect Proton password/);
    assert.match(JOIN_MESSAGES.password, /Proton account login password/);
    assert.equal(JOIN_MESSAGES.password.includes('Confirm the address'), false);
});

test('enrollment permissions are four full read-write service toggles', () => {
    const html = readFileSync(join(root, 'index.html'), 'utf8');
    const css = readFileSync(join(root, 'join.css'), 'utf8');
    assert.match(html, /Read and write selected services/);
    for (const id of ["mail_admin", "calendar_admin"]) assert.ok(html.includes(`type="checkbox" id="${id}">`));
    for (const id of ['mail', 'drive', 'calendar', 'contacts']) {
        assert.match(html, new RegExp(`id="${id}"[^>]*checked`));
    }
    for (const gone of ['id="agent"', 'id="content"', 'id="send"', 'id="edit_contacts"', 'id="edit_events"', 'Read inbox metadata', 'Read email content']) {
        assert.equal(html.includes(gone), false, gone);
    }
    assert.match(js, /const services = \['mail','drive','calendar','contacts'\]/);
    assert.match(js, /permissions=Object\.fromEntries\(options\.map/);
    assert.equal(js.includes("'edit_contacts'"), false);
    assert.equal(js.includes("'edit_events'"), false);
    assert.match(js, /action !== 'approve'/);
    assert.match(js, /noticeForApprove\(r\)/);
    assert.match(css, /#6D4AFF/);
    assert.match(css, /accent-color:var\(--proton\)/);
});

test('bad password stays on the sign-in step without reconfirming email', () => {
    const session = createJoinSession({ticket: TICKET, nonce: NONCE});
    session.advance({step: 'proof', nonce: NONCE});
    const retry = session.advance({step: 'begin', retry: true, reason: 'proof', http_status: 422, proton_code: 8002});
    assert.equal(retry.screen, 'sign');
    assert.equal(retry.restart, true);
    assert.equal(retry.notice, JOIN_MESSAGES.password);
    assert.equal(session.nonce, undefined);
    const html = readFileSync(join(root, 'index.html'), 'utf8');
    const css = readFileSync(join(root, 'join.css'), 'utf8');
    assert.match(html, /id="signError"[^>]*role="alert"/);
    assert.match(html, /id="signError"[\s\S]*id="password"/);
    assert.match(css, /\.alert\{/);
    assert.match(js, /showSignError/);
    assert.match(js, /proton_code\) === 8002/);
    assert.match(js, /send\('begin', \{address: el\('address'\)\.value\.trim\(\)\}\)/);
    assert.match(js, /r\.signed===true\?'verified':'unsigned'/);
});

test('approve publish failures stay visible instead of resetting silently', () => {
    assert.equal(noticeForApprove({step: 'approve', retry: true, reason: 'publish'}), JOIN_MESSAGES.publish);
    assert.equal(noticeForApprove({step: 'approve', send: true}), null);
    assert.match(JOIN_MESSAGES.publish, /Try Approve again/);
    assert.match(js, /r\.retry/);
    assert.match(js, /JOIN_MESSAGES\.publish/);
    const session = createJoinSession({ticket: TICKET, nonce: NONCE});
    const shown = session.advance({step: 'approve', retry: true, reason: 'publish'});
    assert.equal(shown.notice, JOIN_MESSAGES.publish);
    assert.equal(shown.screen, 'choices');
});

console.log(passed + ' enrollment join checks passed.');
