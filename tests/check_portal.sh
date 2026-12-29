#!/bin/bash
# Source checks for the enrollment portal. No browser or live login.
set -euo pipefail
cd "$(dirname "$0")/.."
html=native/portal/index.html
css=native/portal/join.css
js=native/portal/join.js
[[ -s $html && -s $css && -s $js ]]
grep -Fq 'Join ProtonSync' "$html"
grep -Fq 'id="address"' "$html"
grep -Fq 'I completed verification' "$html"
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
grep -Fq 'Verification is not finished yet' "$js"
grep -Fq 'family-[a-f0-9]{16}' "$js"
if grep -Eq '\.style\.|style=' "$js"; then
    echo 'Portal script must not assign inline styles.' >&2
    exit 1
fi
if grep -Fq "addEventListener('pagehide',close)" "$js"; then
    echo 'Backgrounding the enrollment page must not drop the session.' >&2
    exit 1
fi
echo 'Portal enrollment markup, prefill, recovery and CSP checks passed.'
