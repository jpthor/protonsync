#!/bin/bash
# Source checks for the enrollment portal. No browser or live login.
set -euo pipefail
cd "$(dirname "$0")/.."
html=native/portal/index.html
css=native/portal/join.css
js=native/portal/join.js
watch=native/portal/human-verify.js
[[ -s $html && -s $css && -s $js && -s $watch ]]
grep -Fq 'Join ProtonSync' "$html"
grep -Fq 'id="address"' "$html"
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
grep -Fq 'protonsync-join' "$js"
grep -Fq 'sessionStorage' "$js"
grep -Fq "send('resume')" "$js"
grep -Fq 'verifyOpened' "$js"
grep -Fq 'createHumanVerify' "$js"
grep -Fq 'Verification is not finished yet' "$js"
grep -Fq 'family-[a-f0-9]{16}' "$js"
grep -Fq 'visibilitychange' "$watch"
grep -Fq "addEventListener('focus'" "$watch"
grep -Fq 'MIN_INTERVAL_MS' "$watch"
if grep -Eq '\.style\.|style=' "$js" "$watch"; then
    echo 'Portal script must not assign inline styles.' >&2
    exit 1
fi
if grep -Fq "addEventListener('pagehide',close)" "$js"; then
    echo 'Backgrounding the enrollment page must not drop the session.' >&2
    exit 1
fi
node tests/check_human_verify.mjs
echo 'Portal enrollment markup, prefill, recovery and CSP checks passed.'
