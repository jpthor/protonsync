#!/bin/bash
# Source checks for the enrollment portal. No browser or live login.
set -euo pipefail
cd "$(dirname "$0")/.."
html=native/portal/index.html
css=native/portal/join.css
js=native/portal/join.js
flow=native/portal/join-flow.js
qr=native/portal/davx5-qr.js
watch=native/portal/human-verify.js
[[ -s $html && -s $css && -s $js && -s $flow && -s $qr && -s $watch ]]
grep -Fq 'Join ProtonSync' "$html"
grep -Fq 'id="address"' "$html"
grep -Fq 'id="mail_admin"' "$html"
grep -Fq 'id="calendar_admin"' "$html"
grep -Fq 'Read and write selected services.' "$html"
grep -Fq 'id="mail"' "$html"
grep -Fq 'id="drive"' "$html"
grep -Fq 'id="calendar"' "$html"
grep -Fq 'id="contacts"' "$html"
if grep -Eq 'id="(agent|content|send|edit_contacts|edit_events)"|Read inbox metadata|Read email content|Create and edit contacts|Create and edit events|List and download Drive files' "$html"; then
    echo 'Enrollment must present four full read-write service toggles.' >&2
    exit 1
fi
grep -Fq "const services = ['mail','drive','calendar','contacts']" "$js"
grep -Fq 'noticeForApprove' "$js"
grep -Fq 'Check verification again' "$html"
grep -Fq 'id="humanWait"' "$html"
grep -Fq 'id="resume"' "$html"
if grep -Fq 'I completed verification' "$html"; then
    echo 'The verification fallback must stay hidden until Proton is opened.' >&2
    exit 1
fi
if grep -Eiq '<iframe|verify\.proton\.me.*iframe' "$html"; then
    echo 'Proton verification cannot be embedded in the enrollment page.' >&2
    exit 1
fi
if grep -Eq 'style=|<style' "$html"; then
    echo 'Enrollment HTML must not use inline styles.' >&2
    exit 1
fi
grep -Fq '#6D4AFF' "$css"
grep -Fq '#5636D6' "$css"
grep -Fq '#F6F4FF' "$css"
if grep -Eq 'style=' "$css"; then
    echo 'Portal CSS must stay in the stylesheet.' >&2
    exit 1
fi
grep -Fq 'protonsync-join' "$flow"
grep -Fq 'sessionStorage' "$js"
grep -Fq "send('resume')" "$js"
grep -Fq 'requestBody(action, ticket, nonce, fields)' "$js"
grep -Fq 'loadJoinState(location.hash, sessionStorage)' "$js"
grep -Fq 'noticeForBegin' "$js"
grep -Fq 'noticeForRetry' "$js"
grep -Fq 'noticeForApprove' "$js"
grep -Fq 'Could not finish connecting this account' "$flow"
grep -Fq 'Incorrect Proton password' "$flow"
grep -Fq 'id="signError"' "$html"
grep -Fq 'role="alert"' "$html"
grep -Fq 'showSignError' "$js"
grep -Fq "r.signed===true?'verified':'unsigned'" "$js"
grep -Fq 'Proton rate-limited sign-in attempts (HTTP 429)' "$flow"
grep -Fq 'nonce = undefined' "$js"
if grep -Fq 'nonce = null' "$js" || grep -Fq 'ticket = nonce = null' "$js"; then
    echo 'Enrollment recovery must reset nonce to undefined, never null.' >&2
    exit 1
fi
if grep -Fq 'JSON.stringify({action, ticket, nonce' "$js"; then
    echo 'Begin requests must omit nonce from the JSON body.' >&2
    exit 1
fi
grep -Fq 'verifyOpened' "$js"
grep -Fq 'createHumanVerify' "$js"
grep -Fq 'Verification is not finished yet' "$js"
grep -Fq 'family-[a-f0-9]{16}' "$flow"
grep -Fq 'reissue' "$flow"
grep -Fq 'id="reissueConfirm"' "$html"
grep -Fq 'private reissue link' "$flow"
grep -Fq "send('reissue',{confirm:true})" "$js"
grep -Fq "credentials:(action==='approve'||action==='reissue')?'same-origin':'omit'" "$js"
grep -Fq 'visibilitychange' "$watch"
grep -Fq "addEventListener('focus'" "$watch"
grep -Fq "addEventListener('blur'" "$watch"
grep -Fq 'MIN_INTERVAL_MS' "$watch"
if grep -Eq '\.style\.|style=' "$js" "$watch" "$qr"; then
    echo 'Portal script must not assign inline styles.' >&2
    exit 1
fi
grep -Fq "from './davx5-qr.js'" "$js"
grep -Fq 'data-android-qr' "$js"
grep -Fq 'davx5LoginUri' "$js"
grep -Fq 'forgetQr' "$js"
if grep -Eiq 'https?://[^/]*qr|chart\.googleapis|qrserver|api\.qr' "$js" "$qr"; then
    echo 'Android QR codes must be generated locally.' >&2
    exit 1
fi
if grep -Fq "addEventListener('pagehide',close)" "$js"; then
    echo 'Backgrounding the enrollment page must not drop the session.' >&2
    exit 1
fi
node tests/check_human_verify.mjs
node native/portal/join.test.mjs
node --check native/portal/davx5-qr.js
echo 'Portal enrollment markup, prefill, recovery and CSP checks passed.'
