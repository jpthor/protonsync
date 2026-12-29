// Behavioral checks for enrollment human-verification auto-check.
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {dirname, join} from 'node:path';
import {fileURLToPath} from 'node:url';
import {
    BACKOFF_MS, CHECKING_TEXT, FALLBACK_LABEL, MAX_AUTO_ATTEMPTS, MIN_INTERVAL_MS,
    PENDING_TEXT, WAITING_TEXT, backoffDelay, createHumanVerify
} from '../native/portal/human-verify.js';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const html = readFileSync(join(root, 'native/portal/index.html'), 'utf8');
const js = readFileSync(join(root, 'native/portal/join.js'), 'utf8');

function fakeNode(init = {}) {
    const listeners = new Map();
    return {
        hidden: init.hidden ?? false,
        disabled: init.disabled ?? false,
        textContent: init.textContent ?? '',
        addEventListener(type, fn) {
            const list = listeners.get(type) || [];
            list.push(fn);
            listeners.set(type, list);
        },
        removeEventListener(type, fn) {
            listeners.set(type, (listeners.get(type) || []).filter(item => item !== fn));
        },
        dispatch(type, event = {preventDefault() {}}) {
            for (const fn of listeners.get(type) || []) fn(event);
        },
        listenerCount(type) { return (listeners.get(type) || []).length; }
    };
}

function fakeClock() {
    let t = 0, next = 1;
    const timers = new Map();
    return {
        now: () => t,
        delay(fn, ms) {
            const id = next++;
            timers.set(id, {at: t + Math.max(0, ms), fn});
            return id;
        },
        cancel(id) { timers.delete(id); },
        pending() { return timers.size; },
        async advance(ms) {
            const end = t + ms;
            for (;;) {
                let dueId = null, due = null;
                for (const [id, timer] of timers) {
                    if (timer.at <= end && (!due || timer.at < due.at || (timer.at === due.at && id < dueId))) {
                        dueId = id;
                        due = timer;
                    }
                }
                if (!due) break;
                t = due.at;
                timers.delete(dueId);
                due.fn();
                await Promise.resolve();
                await Promise.resolve();
            }
            t = end;
        }
    };
}

function harness(options = {}) {
    const clock = fakeClock();
    const link = fakeNode();
    const button = fakeNode({hidden: true, disabled: true, textContent: FALLBACK_LABEL});
    const wait = fakeNode({hidden: true, textContent: WAITING_TEXT});
    const document = fakeNode();
    document.visibilityState = 'visible';
    const window = fakeNode();
    const calls = [];
    let pending = options.pending !== false;
    let fail = false;
    let release;
    const verify = () => {
        calls.push(clock.now());
        if (options.hang) {
            return new Promise(resolve => { release = resolve; });
        }
        if (fail) return Promise.reject(new Error('network'));
        return Promise.resolve(pending ? 'pending' : 'done');
    };
    let opened = false;
    const human = createHumanVerify({
        link, button, wait, document, window,
        now: clock.now, delay: clock.delay, cancel: clock.cancel,
        isActive: () => options.active !== false,
        verify,
        persistOpened: value => { opened = value; }
    });
    return {
        clock, link, button, wait, document, window, human, calls,
        opened: () => opened,
        setPending(value) { pending = value; },
        setFail(value) { fail = value; },
        finishHang(result = 'pending') { release?.(result); },
        leave() {
            document.visibilityState = 'hidden';
            document.dispatch('visibilitychange');
            window.dispatch('blur');
        },
        async resume() {
            document.visibilityState = 'visible';
            document.dispatch('visibilitychange');
            window.dispatch('focus');
            await flush();
        }
    };
}

async function flush() {
    await Promise.resolve();
    await Promise.resolve();
}

let passed = 0;
async function test(name, fn) {
    await fn();
    passed += 1;
    console.log('ok', name);
}

await test('markup hides the fallback button and does not embed Proton', () => {
    assert.match(html, /id="resume"[^>]*hidden/);
    assert.match(html, /Check verification again/);
    assert.doesNotMatch(html, /I completed verification/);
    assert.doesNotMatch(html, /<iframe/i);
    assert.match(html, /id="humanWait"/);
    assert.match(js, /createHumanVerify/);
    assert.match(js, /verifyOpened/);
    assert.doesNotMatch(js, /iframe/i);
});

await test('button stays hidden before the verification link is opened', async () => {
    const env = harness();
    env.human.enter(false);
    assert.equal(env.button.hidden, true);
    assert.equal(env.wait.hidden, true);
    env.leave();
    await env.resume();
    await env.clock.advance(20000);
    await flush();
    assert.equal(env.calls.length, 0);
    assert.equal(env.button.hidden, true);
});

await test('opening the link records state and shows the waiting status', () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    assert.equal(env.human.opened(), true);
    assert.equal(env.opened(), true);
    assert.equal(env.wait.hidden, false);
    assert.equal(env.wait.textContent, WAITING_TEXT);
    assert.equal(env.button.hidden, false);
    assert.equal(env.button.disabled, false);
    assert.equal(env.button.textContent, FALLBACK_LABEL);
});

await test('no blind polling while the enrollment tab stays visible', async () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    env.window.dispatch('focus');
    await env.clock.advance(20000);
    await flush();
    assert.equal(env.calls.length, 0);
    assert.equal(env.human.snapshot().pollTimer, false);
    assert.equal(env.button.hidden, false);
});

await test('auto-check fires on visibilitychange and focus after the link is opened', async () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    env.leave();
    await env.resume();
    assert.equal(env.calls.length, 1);
    assert.equal(env.wait.textContent, PENDING_TEXT);

    const again = harness();
    again.human.enter(false);
    again.link.dispatch('click');
    again.window.dispatch('blur');
    again.window.dispatch('focus');
    await flush();
    assert.equal(again.calls.length, 1);
});

await test('fallback button appears as soon as the verification link is opened', async () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    assert.equal(env.button.hidden, false);
    assert.equal(env.button.disabled, false);
    env.leave();
    await env.resume();
    assert.equal(env.calls.length, 1);
    assert.equal(env.button.hidden, false);
    assert.equal(env.button.disabled, true);
    assert.match(env.button.textContent, /Check again in \d+s/);
    await env.clock.advance(MIN_INTERVAL_MS - 1);
    await flush();
    assert.equal(env.button.disabled, true);
    assert.equal(env.calls.length, 1);
    await env.clock.advance(1);
    await flush();
    assert.equal(env.button.disabled, false);
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, 2);
});

await test('rate limit deduplicates in-flight checks and enforces cooldown plus backoff', async () => {
    const env = harness({hang: true});
    env.human.enter(false);
    env.link.dispatch('click');
    env.leave();
    env.document.visibilityState = 'visible';
    env.document.dispatch('visibilitychange');
    env.window.dispatch('focus');
    env.window.dispatch('focus');
    await flush();
    assert.equal(env.calls.length, 1);
    env.finishHang('pending');
    await flush();
    assert.equal(env.human.snapshot().inFlight, false);

    env.window.dispatch('blur');
    env.window.dispatch('focus');
    await flush();
    assert.equal(env.calls.length, 1);

    await env.clock.advance(MIN_INTERVAL_MS - 1);
    env.window.dispatch('blur');
    env.window.dispatch('focus');
    await flush();
    assert.equal(env.calls.length, 1);

    await env.clock.advance(1);
    await flush();
    assert.equal(env.calls.length, 2);
    env.finishHang('pending');
    await flush();

    const before = env.calls.length;
    await env.clock.advance(backoffDelay(2) - 1);
    env.window.dispatch('blur');
    env.window.dispatch('focus');
    await flush();
    assert.equal(env.calls.length, before);
    await env.clock.advance(1);
    await flush();
    assert.equal(env.calls.length, before + 1);
    env.finishHang('pending');
    await flush();
    assert.deepEqual(BACKOFF_MS, [5000, 8000, 12000, 18000]);
});

await test('manual fallback respects the same cooldown', async () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, 1);
    assert.equal(env.button.disabled, true);
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, 1);
    env.leave();
    await env.clock.advance(MIN_INTERVAL_MS);
    await flush();
    env.document.visibilityState = 'visible';
    assert.equal(env.button.disabled, false);
    assert.equal(env.button.textContent, FALLBACK_LABEL);
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, 2);
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, 2);
});

await test('automatic return checks stop after the attempt cap', async () => {
    const env = harness();
    env.human.enter(false);
    env.link.dispatch('click');
    for (let i = 0; i < MAX_AUTO_ATTEMPTS + 3; i++) {
        env.leave();
        await env.clock.advance(BACKOFF_MS[BACKOFF_MS.length - 1]);
        await env.resume();
    }
    assert.equal(env.calls.length, MAX_AUTO_ATTEMPTS);
    env.button.dispatch('click');
    await flush();
    assert.equal(env.calls.length, MAX_AUTO_ATTEMPTS + 1);
});

await test('timers clear when verification succeeds, errors out, or the step is left', async () => {
    const success = harness();
    success.human.enter(false);
    success.link.dispatch('click');
    success.setPending(false);
    success.leave();
    await success.resume();
    assert.equal(success.human.snapshot().active, false);
    assert.equal(success.clock.pending(), 0);
    await success.clock.advance(30000);
    await flush();
    assert.equal(success.calls.length, 1);

    const cancelled = harness();
    cancelled.human.enter(false);
    cancelled.link.dispatch('click');
    cancelled.leave();
    await cancelled.resume();
    cancelled.human.stop();
    assert.equal(cancelled.clock.pending(), 0);
    assert.equal(cancelled.button.hidden, true);
    assert.equal(cancelled.link.listenerCount('click'), 0);
    await cancelled.clock.advance(30000);
    await flush();
    assert.equal(cancelled.calls.length, 1);

    const failed = harness();
    failed.human.enter(false);
    failed.link.dispatch('click');
    failed.setFail(true);
    failed.leave();
    await failed.resume();
    failed.human.stop();
    assert.equal(failed.clock.pending(), 0);
    const seen = failed.calls.length;
    await failed.clock.advance(30000);
    await flush();
    assert.equal(failed.calls.length, seen);
});

await test('reload restore checks after the link was already opened', async () => {
    const env = harness();
    env.human.enter(true);
    assert.equal(env.human.opened(), true);
    assert.equal(env.wait.hidden, false);
    await flush();
    assert.equal(env.calls.length, 1);
    assert.equal(env.wait.textContent, PENDING_TEXT);
    assert.equal(env.button.hidden, false);
});

console.log(passed + ' human verification checks passed.');
