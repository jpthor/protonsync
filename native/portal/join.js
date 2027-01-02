// SPDX-License-Identifier: GPL-3.0-only
import '@protontech/crypto/polyfill';
import { CryptoProxy } from '@protontech/crypto';
import { Api } from '@protontech/crypto/proxy/endpoint/api.ts';
import { getSrp, computeKeyPassword } from '@protontech/crypto/srp';
import { createHumanVerify } from './human-verify.js';
import {
    JOIN_MESSAGES, dropStore, liveNonce, loadJoinState, noticeForApprove, noticeForBegin, noticeForRetry, persistPayload, requestBody, writeStore
} from './join-flow.js';
import { QR_TTL_MS, davx5LoginUri, loginQrSvg } from './davx5-qr.js';

const el = id => document.getElementById(id);
const loaded = loadJoinState(location.hash, sessionStorage);
if (loaded.fromHash) history.replaceState(null, '', location.pathname);
let label = loaded.label, ticket = loaded.ticket, nonce = liveNonce(loaded.nonce), expected, password, info, salt;
let busy = false, canSend = false, setupLink = false, setupMail = false, step = loaded.step || 'welcome';
let verifyOpened = loaded.verifyOpened === true, reissue = loaded.reissue === true;
if (loaded.address) el('address').value = loaded.address;
const persist = () => writeStore(sessionStorage, persistPayload({label, ticket, nonce, address: el('address').value.trim(), step, verifyOpened, reissue}));
const notice = text => { el('message').textContent = text; };
const showSignError = text => {
    const banner = el('signError');
    banner.textContent = text || '';
    banner.hidden = !text;
};
let human;
const show = (id, progress) => {
    if (human && id !== 'human') human.stop();
    document.querySelectorAll('section').forEach(section => section.hidden = section.id !== id);
    el('progress').textContent = progress;
    el('cancel').hidden = ['welcome', 'finish', 'closed', 'pairing'].includes(id);
    if (id !== 'sign') showSignError('');
    step = id;
    persist();
    window.scrollTo(0, 0);
};
let round=0, timer, receipt, qrTimer;
function forgetPair() {
    round++;
    clearTimeout(timer);
    receipt=undefined;
    el('ask').textContent='';
}
function forgetQr() {
    clearTimeout(qrTimer);
    qrTimer=undefined;
    document.querySelectorAll('[data-android-qr]').forEach(node => node.remove());
}
const clearSecrets = () => {
    forgetPair();
    forgetQr();
    password = expected = info = salt = null;
    for (const id of ['otp', 'password', 'mailpass']) el(id).value = '';
    el('check').removeAttribute('href');
    el('calendars').replaceChildren();
    el('details').replaceChildren();
};
const close = () => {
    clearSecrets();
    ticket = null;
    nonce = undefined;
    dropStore(sessionStorage);
    notice('');
    el('recoverHelpClosed').hidden=true;
    show('closed', 'Finished');
};
const friendly = {
    verify: 'Verification is not finished yet. Finish the check at verify.proton.me, then return here.',
    confirm: 'That authenticator code did not work. Wait for a new 6-digit code and try again.',
    unlock: 'That mailbox password did not work. Check it and try again.',
    approve: 'Approval did not finish. Review access and try again.',
    proof: 'Sign-in did not finish. Check the password and try again.',
    password: JOIN_MESSAGES.password,
    begin: JOIN_MESSAGES.begin,
    expired: JOIN_MESSAGES.expired,
    invalid_link: JOIN_MESSAGES.invalid_link,
    address: JOIN_MESSAGES.address,
    attempts: JOIN_MESSAGES.attempts,
    reissue: JOIN_MESSAGES.reissue_confirm,
    network: 'The connection dropped. Stay on this page and try again.',
    busy: 'Still working. Wait a moment, then try again.'
};
window.addEventListener('pagehide', persist);
window.addEventListener('pageshow', () => { if (ticket && nonce) resumeSession(); });
document.addEventListener('visibilitychange', () => {
    if (document.visibilityState !== 'visible' || !ticket || !nonce || busy) return;
    if (step === 'human') return;
    resumeSession();
});
const setBusy = (btn, on) => {
    busy = on;
    if (btn) btn.disabled = on;
};
const run = (id, fn) => {
    const target = el(id);
    target.addEventListener(target.tagName === 'FORM' ? 'submit' : 'click', async event => {
        event.preventDefault();
        if (busy) return;
        const btn = id==='approve' ? el('proceed') : target.querySelector('button') || target;
        setBusy(btn, true);
        notice('Working…');
        try {
            const next = await fn();
            if (id==='approve' && next && next.step==='approve') {
                await advance({...next, retry:true});
                return;
            }
            notice('');
            if (next) await advance(next);
        } catch (err) {
            await recover(err);
        } finally { setBusy(btn, false); }
    });
};
async function send(action, fields = {}) {
    const request = () => fetch('/join/' + label, {
        method:'POST', credentials:(action==='approve'||action==='reissue')?'same-origin':'omit', redirect:'error', cache:'no-store',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify(requestBody(action, ticket, nonce, fields))
    });
    let response;
    for (let i=0; i<3; i++) {
        try { response = await request(); break; }
        catch {
            if (i===2) throw Error('network');
            notice(friendly.network);
            await new Promise(resolve=>setTimeout(resolve, 800 * (i+1)));
        }
    }
    // Only the missing route is retried, before any sign-in attempt.
    for (let i=0; action==='begin' && response.status===404 && i<15; i++) {
        notice('Your invitation is being prepared. Keep this page open…');
        await new Promise(resolve=>setTimeout(resolve,5000));
        try { response = await request(); }
        catch { throw Error('network'); }
    }
    if (!response.ok) {
        // Approval failures must surface. A silent resume would redraw the
        // permissions form and look like the Approve click did nothing.
        if (nonce && action !== 'resume' && action !== 'begin' && action !== 'approve') {
            try { return await send('resume'); } catch { /* fall through */ }
        }
        throw Error(action);
    }
    return response.json();
}
async function recover(err) {
    const reason = err && err.message;
    if (ticket && nonce) {
        try {
            const current = await send('resume');
            await advance(current);
            notice(friendly[current.step] || friendly[reason] || 'Please try that step again.');
            return;
        } catch { /* keep the invite and let the user retry */ }
    }
    if (ticket) {
        nonce = undefined;
        persist();
        el('intro').hidden = true;
        el('begin').hidden = false;
        show('welcome', 'Try again');
        notice(friendly[reason] || 'Setup paused. Confirm the invited address to continue. You do not need a new invitation.');
        return;
    }
    notice('Open your private invitation link to continue.');
}
async function resumeSession() {
    if (!ticket || !nonce || busy) return;
    try {
        const current = await send('resume');
        if (current && current.step && current.step !== 'begin') await advance(current);
    } catch { /* keep the current screen */ }
}
const enabled = id => !el(id).disabled && el(id).checked;
const services = ['mail','drive','calendar','contacts'];
const options = ['mail_admin','calendar_admin','mail','drive','calendar','contacts','iphone','android','phone_calendar'];
const grok = () => services.some(enabled);
function controls() {
    const phones=enabled('iphone') || enabled('android');
    const sync=el('phone_calendar');
    if (!phones) sync.checked=false;
    else if (sync.disabled && el('calendars').querySelector('input')) sync.checked=true;
    sync.disabled=!phones;
    const calendars=el('calendars').querySelectorAll('input');
    if (!calendars.length) {
        for (const key of ['calendar','phone_calendar']) el(key).disabled=true;
    }
    for(const service of ['mail','calendar']){
        const extra=el(service+'_admin');
        extra.disabled=!enabled(service) || (service==='mail' && !canSend);
        if(extra.disabled) extra.checked=false;
    }
    el('allgrants').textContent=grants().every(enabled)?'Clear all':'Select all';
    el('allcalendars').textContent=Array.from(calendars).every(c=>c.checked)?'Clear all':'Select all';
    el('mailSetup').hidden=!(setupMail && (enabled('iphone') || grok()));
    el('linkWarning').hidden=!(setupLink && grok());
    el('proceed').textContent=setupLink?'Approve':grok()?'Continue':'Connect my phone';
    el('picker').hidden = !(enabled('calendar') || enabled('phone_calendar'));
}
const grants=()=>services.filter(k=>el('calendars').querySelector('input') || k!=='calendar');
el('allgrants').onclick=()=>{
    const all=grants();
    const on=!all.every(enabled);
    for(const key of all) el(key).checked=on;
    controls();
};
el('allcalendars').onclick=()=>{
    const list=Array.from(el('calendars').querySelectorAll('input'));
    const on=!list.every(c=>c.checked);
    for(const item of list) item.checked=on;
    controls();
};
el('approve').addEventListener('change',controls);
async function unlock(pass) {
    const derived = await computeKeyPassword(pass, salt);
    password = null;
    return send('unlock', {derived});
}
function detail(title, value, container=el('details')) {
    const name=document.createElement('h2'), code=document.createElement('code'), copy=document.createElement('button');
    name.textContent=title;
    code.textContent=value;
    copy.className='quiet';
    copy.textContent='Copy';
    copy.onclick=async () => {
        try { await navigator.clipboard.writeText(code.textContent); copy.textContent='Copied'; }
        catch { notice('Select the text to copy it.'); }
    };
    container.append(name,code,copy);
}
async function advance(r) {
    if (!r || !r.step) throw Error('begin');
    const beginNotice = noticeForBegin(r);
    if (beginNotice) {
        if (reissue && r.step==='invalid_link') {
            nonce = undefined;
            persist();
            el('intro').hidden = true;
            el('begin').hidden = false;
            show('welcome', 'Try again');
            notice(JOIN_MESSAGES.reissue_expired);
            return;
        }
        nonce = undefined;
        persist();
        el('intro').hidden = true;
        el('begin').hidden = false;
        show('welcome', 'Try again');
        notice(beginNotice);
        return;
    }
    if (r.step==='expired' && !r.link) {
        nonce = undefined;
        persist();
        el('begin').hidden = false;
        show('welcome', 'Try again');
        notice(reissue ? JOIN_MESSAGES.reissue_expired : friendly.expired);
        return;
    }
    if (r.step==='begin' && r.retry) {
        nonce = undefined;
        persist();
        if (Number(r.proton_code) === 8002 && el('address').value.trim()) {
            const text = noticeForRetry(r) || JOIN_MESSAGES.password;
            try {
                const next = await send('begin', {address: el('address').value.trim()});
                if (next && next.step === 'proof') {
                    await advance(next);
                    showSignError(text);
                    return;
                }
                await advance(next);
                notice(text);
                return;
            } catch {
                el('intro').hidden = true;
                el('begin').hidden = false;
                show('welcome', 'Try again');
                notice(text);
                return;
            }
        }
        el('begin').hidden = false;
        show('welcome', 'Try again');
        notice(noticeForRetry(r) || friendly.proof);
        return;
    }
    switch(r.step) {
        case 'proof':
            nonce=r.nonce;
            info=r.info;
            persist();
            el('identity').textContent=el('address').value;
            show('sign','1 / 3 · Sign in');
            break;
        case 'verify': {
            const url = new URL(r.url);
            if (url.origin !== 'https://verify.proton.me' || url.pathname !== '/' || url.username || url.password) throw Error('verify');
            el('check').href=url.href;
            show('human','1 / 3 · Verify');
            human.enter(verifyOpened);
            if (r.retry && !verifyOpened) notice(friendly.verify);
            break;
        }
        case 'confirm':
            if (r.retry) {
                show('factor','1 / 3 · Verify');
                notice(friendly.confirm);
                break;
            }
            if (expected && r.proof !== expected) {
                await send('cancel');
                throw Error('proof');
            }
            expected=null;
            if (!r.second) return advance(await send('confirm'));
            show('factor','1 / 3 · Verify');
            if (r.retry) notice(friendly.confirm);
            break;
        case 'unlock':
            salt=r.salt;
            if (r.mode===1 && password && !r.retry) return advance(await unlock(password));
            password=null;
            show('mailbox','1 / 3 · Unlock');
            if (r.retry) notice(friendly.unlock);
            break;
        case 'approve':
            if (r.retry) {
                show('choices', setupLink?'2 / 3 · Permissions':'Permissions');
                notice(noticeForApprove(r) || JOIN_MESSAGES.publish);
                break;
            }
            canSend=r.send===true;
            el('verified').textContent=r.address;
            el('approve').reset();
            setupLink=r.setup_link===true;
            setupMail=canSend && r.email_setup===true;
            el('iphone').checked=/iPhone/.test(navigator.userAgent);
            el('phone_calendar').disabled=true;
            el('calendars').replaceChildren();
            for (const row of r.calendars) {
                const option=document.createElement('input'), line=document.createElement('label');
                option.type='checkbox';
                option.value=row.id;
                option.checked=r.calendars.length<=32;
                line.append(option,document.createTextNode(row.name));
                el('calendars').append(line);
            }
            for (const key of grants()) el(key).checked=true;
            el('allcalendars').hidden=r.calendars.length>32;
            if (r.calendars.length>32) notice('Choose up to 32 calendars.');
            controls();
            show('choices',setupLink?'2 / 3 · Permissions':'Permissions');
            break;
        case 'offer':
            if (!/^[0-9a-f]{64}$/.test(r.link)) throw Error();
            forgetPair();
            el('ask').textContent='Connect me to ProtonSync\n'+location.origin+'/connect.txt#'+label+'.'+r.link;
            el('pairintro').textContent='Paste this message into your private Grok chat.';
            el('outbound').hidden=el('waiting').hidden=el('duration').hidden=false;
            el('pairform').hidden=el('renew').hidden=true;
            el('copy').textContent='Copy message';
            show('pairing','3 / 3 · Pairing');
            watch(round);
            break;
        case 'expired':
            forgetPair();
            el('outbound').hidden=el('waiting').hidden=el('duration').hidden=el('pairform').hidden=true;
            el('pairintro').textContent='This link is no longer active. Create a new link to connect your Grok.';
            el('renew').hidden=false;
            break;
        case 'done':
            clearSecrets();
            ticket=null;
            nonce=undefined;
            dropStore(sessionStorage);
            show('finish','3 / 3 · Done');
            el('result').textContent='Setup ready';
            el('save').textContent=[
                r.email_setup?'Check your Proton inbox for “Your ProtonSync setup”.':'',
                r.iphone || r.android?'Save your phone password'+(r.iphone && r.android?'s':'')+' before closing.':''
            ].filter(Boolean).join(' ');
            el('save').hidden=!el('save').textContent;
            if (r.bot_link) {
                const copy=document.createElement('button'), note=document.createElement('p');
                const message='Connect me to ProtonSync\n'+r.bot_link;
                note.textContent='Paste into your private Grok chat. One use · 72 hours.';
                copy.textContent='Copy Grok message';
                copy.onclick=async()=>{
                    try { await navigator.clipboard.writeText(message); copy.textContent='Copied'; }
                    catch {
                        const code=document.createElement('code');
                        code.textContent=message;
                        code.className='wrap';
                        copy.replaceWith(code);
                    }
                };
                el('details').append(copy,note);
            }
            if (r.paired) {
                const text=document.createElement('p');
                text.textContent='Grok paired. Access expires '+new Date(r.expires*1000).toLocaleDateString()+'.';
                el('details').append(text);
            }
            if (r.iphone) {
                const dav=new URL(r.dav);
                const port=dav.port || '443';
                const manual=document.createElement('details');
                const summary=document.createElement('summary');
                summary.textContent='Manual iPhone setup';
                manual.append(summary);
                detail('iPhone password',r.iphone);
                if (r.iphone_profile) {
                    const install=document.createElement('a');
                    install.className='install';
                    install.href='/join/'+label+'?iphone.mobileconfig';
                    install.target='_blank';
                    install.rel='noopener noreferrer';
                    install.textContent='Install on iPhone';
                    const how=document.createElement('p');
                    how.textContent='Tap Allow in Safari, then Settings → Profile Downloaded → Install. Check the '+(r.signed===true?'verified':'unsigned')+' profile lists '+dav.hostname+'. Enter the password above when asked.';
                    const expires=Date.now()+900000;
                    install.onclick=event=>{
                        if (Date.now()>=expires) {
                            event.preventDefault();
                            install.remove();
                            how.textContent='Download expired. Use manual setup below.';
                            manual.open=true;
                        }
                    };
                    el('details').append(install,how);
                } else manual.open=true;
                const note=document.createElement('p');
                note.textContent='Add '+((r.phone_calendar===true || enabled('phone_calendar'))?'CardDAV and CalDAV':'CardDAV')+' with SSL on port '+port+'.';
                manual.append(note);
                detail('iPhone server',dav.hostname,manual);
                detail('Account URL','https://'+dav.hostname+':'+port+'/protonsync/',manual);
                detail('Phone username',r.username,manual);
                el('details').append(manual);
            }
            if (r.android) {
                const text=document.createElement('p');
                text.textContent='Android · Scan the DAVx⁵ QR code, or copy the URL, username and password.';
                el('details').append(text);
                const uri=davx5LoginUri(r.dav, r.username, r.android);
                const svg=uri ? loginQrSvg(uri) : '';
                if (svg) {
                    const wrap=document.createElement('div');
                    wrap.className='qr';
                    wrap.setAttribute('data-android-qr','1');
                    const parsed=new DOMParser().parseFromString(svg, 'image/svg+xml');
                    wrap.append(document.importNode(parsed.documentElement, true));
                    const hint=document.createElement('p');
                    hint.textContent='Scan with DAVx⁵ or a QR scanner. This code is hidden after 15 minutes. Saved copies remain sensitive.';
                    wrap.append(hint);
                    el('details').append(wrap);
                    const expires=Date.now()+QR_TTL_MS;
                    qrTimer=setTimeout(() => {
                        forgetQr();
                        notice('The Android QR code is hidden. Copy the URL, username and password below. Saved copies remain sensitive.');
                    }, Math.max(0, expires-Date.now()));
                }
                detail('DAVx⁵ URL',r.dav);
                detail('Phone username',r.username);
                detail('Android password',r.android);
            }
            break;
        case 'reissue':
            el('reissueIntro').textContent='This signed-in recovery replaces the '+(r.device==='android'?'Android':'iPhone')+' password. The previous password for that phone will stop working. Other devices, pairing and sync history stay unchanged.';
            el('reissueConfirm').checked=false;
            show('reissue','Confirm replacement');
            if (r.retry) notice(JOIN_MESSAGES.reissue_confirm);
            break;
        case 'used':
            close();
            el('recoverHelpClosed').hidden=false;
            notice(JOIN_MESSAGES.used+' '+JOIN_MESSAGES.recover);
            break;
        case 'cancelled':
            close();
            break;
        default: throw Error();
    }
}
run('begin',()=>send('begin',{address:el('address').value.trim()}));
run('secret',async ()=>{
    showSignError('');
    password=el('password').value;
    el('password').value='';
    const proof=await getSrp(info,{username:el('address').value.trim(),password});
    expected=proof.expectedServerProof;
    return send('proof',{client:proof.clientEphemeral,proof:proof.clientProof});
});
async function verifyHuman() {
    if (busy) return 'pending';
    busy = true;
    try {
        const next = await send('verify');
        if (!next || next.step === 'verify') {
            if (next) await advance(next);
            return 'pending';
        }
        notice('');
        await advance(next);
        return 'done';
    } catch (err) {
        await recover(err);
        return step === 'human' ? 'pending' : 'done';
    } finally { busy = false; }
}
human = createHumanVerify({
    link: el('check'),
    button: el('resume'),
    wait: el('humanWait'),
    document,
    window,
    isActive: () => step === 'human' && !!ticket && !!nonce,
    verify: verifyHuman,
    persistOpened: value => { verifyOpened = !!value; persist(); }
});
run('second',()=>{
    const factor=el('otp').value;
    el('otp').value='';
    return send('confirm',{factor});
});
run('unlock',()=>{
    const value=el('mailpass').value;
    el('mailpass').value='';
    return unlock(value);
});
function approve(confirmation) {
    const permissions=Object.fromEntries(options.map(key=>[key,enabled(key)]));
    if (setupLink && grok()) permissions.setup_link=true;
    if (setupMail && (permissions.iphone || grok())) permissions.email_setup=true;
    const calendars=el('picker').hidden ? [] : Array.from(el('calendars').querySelectorAll(':checked'),node=>node.value);
    return send('approve',{permissions, calendars, consent:enabled('consent'),receipt:confirmation});
}
function watch(id) {
    timer=setTimeout(async()=>{
        if(id!==round) return;
        try {
            const r=await send('status');
            if (id!==round) return;
            if (r.step==='waiting') return watch(id);
            if (r.step==='match' && /^[a-f0-9]{64}$/.test(r.receipt)) {
                forgetPair();
                el('pairintro').textContent='Only connect if your Grok says it’s ready. Otherwise, create a new link.';
                el('outbound').hidden=el('waiting').hidden=el('duration').hidden=true;
                receipt=r.receipt;
                el('pairform').hidden=false;
                el('renew').hidden=false;
                return;
            }
        } catch { if(id!==round) return; }
        await advance({step:'expired', link:true});
    },2500);
}
run('reissueForm',()=>{
    if (!el('reissueConfirm').checked) {
        notice(JOIN_MESSAGES.reissue_confirm);
        return;
    }
    return send('reissue',{confirm:true});
});
run('approve',()=>grok() && !setupLink?send('offer'):approve());
run('renew',()=>send('offer'));
run('pairform',()=>approve(receipt));
el('copy').onclick=async()=>{
    try {
        await navigator.clipboard.writeText(el('ask').textContent);
        el('copy').textContent='Copied';
    } catch { notice('Select and copy the message above.'); }
};
el('back').onclick=()=>{
    if (busy) return;
    notice('');
    forgetPair();
    show('choices','2 / 3 · Permissions');
};
el('approve').addEventListener('submit',event=>{
    if (!el('picker').hidden && el('calendars').querySelectorAll(':checked').length>32) {
        event.preventDefault();
        event.stopImmediatePropagation();
        notice('Choose up to 32 calendars.');
        return;
    }
    if (!grok() && !enabled('iphone') && !enabled('android') ||
        !el('picker').hidden && !el('calendars').querySelector(':checked')) {
        event.preventDefault();
        event.stopImmediatePropagation();
        notice('Choose at least one service and select calendars if enabled.');
    }
},true);
run('cancel',async()=>{ try {await send('cancel');} finally {close();} });
el('erase').onclick=close;
if (reissue) {
    el('intro').textContent='Open this private reissue link, confirm the invited address, then sign in. Recovery replaces one phone password after you confirm.';
    document.title='Recover ProtonSync phone access';
}
if (label && ticket && isSecureContext && crypto.subtle) {
    Api.init({});
    CryptoProxy.setEndpoint(new Api());
    persist();
    el('intro').hidden=true;
    el('begin').hidden=false;
    if (nonce) resumeSession();
}
