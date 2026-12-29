// SPDX-License-Identifier: GPL-3.0-only
import '@protontech/crypto/polyfill';
import { CryptoProxy } from '@protontech/crypto';
import { Api } from '@protontech/crypto/proxy/endpoint/api.ts';
import { getSrp, computeKeyPassword } from '@protontech/crypto/srp';

const el = id => document.getElementById(id);
const link = /^#(family-[a-f0-9]{16})\.([a-f0-9]{64})$/.exec(location.hash);
history.replaceState(null, '', location.pathname);
let label = link?.[1], ticket = link?.[2], nonce, expected, password, info, salt;
let busy = false, canSend = false, setupLink = false, setupMail = false;
const notice = text => { el('message').textContent = text; };
const show = (id, step) => {
    document.querySelectorAll('section').forEach(section => section.hidden = section.id !== id);
    el('progress').textContent = step;
    el('cancel').hidden = ['welcome', 'finish', 'closed', 'pairing'].includes(id);
    window.scrollTo(0, 0);
};
let round=0, timer, receipt;
function forgetPair() {
    round++;
    clearTimeout(timer);
    receipt=undefined;
    el('ask').textContent='';
}
const clear = () => {
    forgetPair();
    password = expected = nonce = info = salt = null;
    for (const id of ['otp', 'password', 'mailpass']) el(id).value = '';
    el('check').removeAttribute('href');
    el('calendars').replaceChildren();
    el('details').replaceChildren();
};
const close = () => {
    clear();
    ticket = null;
    notice('');
    show('closed', 'Finished');
};
window.addEventListener('pagehide',close);
const run = (id, fn) => {
    const target = el(id);
    target.addEventListener(target.tagName === 'FORM' ? 'submit' : 'click', async event => {
        event.preventDefault();
        if (busy) return;
        busy = true;
        const btn = id==='approve' ? el('proceed') : target.querySelector('button') || target;
        btn.disabled = true;
        notice('Working…');
        try {
            const next = await fn();
            notice('');
            if (next) await advance(next);
        } catch {
            clear();
            show('welcome', 'Try again');
            notice('Setup could not continue. If you just received the email, allow a minute for provisioning. Check the invited address and link expiry. If approval was already submitted, check the connection before retrying.');
        } finally { busy = false; btn.disabled = false; }
    });
};
async function send(action, fields = {}) {
    const request = () => fetch('/join/' + label, {
        method:'POST', credentials:action==='approve'?'same-origin':'omit', redirect:'error', cache:'no-store',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({action, ticket, nonce, ...fields})
    });
    let response = await request();
    // Only the missing route is retried, before any sign-in attempt.
    for (let i=0; action==='begin' && response.status===404 && i<15; i++) {
        notice('Your invitation is being prepared. Keep this page open…');
        await new Promise(resolve=>setTimeout(resolve,5000));
        response = await request();
    }
    if (!response.ok) throw Error();
    return response.json();
}
const enabled = id => !el(id).disabled && el(id).checked;
const options = ['agent','content','send','contacts','edit_contacts','calendar','edit_events','drive','iphone','android','phone_calendar'];
function controls() {
    for (const key of options.slice(1,8)) el(key).disabled = !enabled('agent');
    if (!canSend) el('send').disabled=true;
    el('extras').hidden = !enabled('agent');
    el('edit_contacts').disabled = !enabled('contacts');
    el('edit_events').disabled = !enabled('calendar');
    const phones=enabled('iphone') || enabled('android');
    const sync=el('phone_calendar');
    if (!phones) sync.checked=false;
    else if (sync.disabled && el('calendars').querySelector('input')) sync.checked=true;
    sync.disabled=!phones;
    const calendars=el('calendars').querySelectorAll('input');
    if (!calendars.length) {
        for (const key of ['calendar','edit_events','phone_calendar']) el(key).disabled=true;
    }
    el('allgrants').textContent=grants().every(enabled)?'Clear all':'Select all';
    el('allcalendars').textContent=Array.from(calendars).every(c=>c.checked)?'Clear all':'Select all';
    el('mailSetup').hidden=!(setupMail && (enabled('iphone') || enabled('agent')));
    el('linkWarning').hidden=!(setupLink && enabled('agent'));
    el('proceed').textContent=setupLink?'Approve':enabled('agent')?'Continue':'Connect my phone';
    el('picker').hidden = !(enabled('calendar') || enabled('phone_calendar'));
}
const grants=()=>options.slice(0,8).filter(k=>(canSend || k!=='send') && (el('calendars').querySelector('input') || !['calendar','edit_events'].includes(k)));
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
    switch(r.step) {
        case 'proof':
            nonce=r.nonce;
            info=r.info;
            el('identity').textContent=el('address').value;
            show('sign','1 / 3 · Sign in');
            break;
        case 'verify': {
            const url = new URL(r.url);
            if (url.origin !== 'https://verify.proton.me' || url.pathname !== '/' || url.username || url.password) throw Error();
            el('check').href=url.href;
            show('human','1 / 3 · Verify');
            break;
        }
        case 'confirm':
            if (!expected || r.proof !== expected) {
                await send('cancel');
                throw Error();
            }
            expected=null;
            if (!r.second) return advance(await send('confirm'));
            show('factor','1 / 3 · Verify');
            break;
        case 'unlock':
            salt=r.salt;
            if (r.mode===1) return advance(await unlock(password));
            password=null;
            show('mailbox','1 / 3 · Unlock');
            break;
        case 'approve':
            canSend=r.send===true;
            el('send').parentElement.hidden=!canSend;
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
                if (/^#[0-9a-f]{6}$/i.test(row.color)) option.style.accentColor=row.color;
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
            clear();
            ticket=null;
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
                        code.style.whiteSpace='pre-wrap';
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
                    how.textContent='Tap Allow in Safari, then Settings → Profile Downloaded → Install. Check the unsigned profile lists '+dav.hostname+'. Enter the password above when asked.';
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
                note.textContent='Add '+(enabled('phone_calendar')?'CardDAV and CalDAV':'CardDAV')+' with SSL on port '+port+'.';
                manual.append(note);
                detail('iPhone server',dav.hostname,manual);
                detail('Account URL','https://'+dav.hostname+':'+port+'/protonsync/',manual);
                detail('Phone username',r.username,manual);
                el('details').append(manual);
            }
            if (r.android) {
                const text=document.createElement('p');
                text.textContent='Android · Choose URL and username in DAVx⁵.';
                el('details').append(text);
                detail('DAVx⁵ URL',r.dav);
                detail('Phone username',r.username);
                detail('Android password',r.android);
            }
            break;
        case 'used':
            close();
            notice('This account has already been connected. This link cannot reveal or replace its credentials.');
            break;
        default: throw Error();
    }
}
run('begin',()=>send('begin',{address:el('address').value.trim()}));
run('secret',async ()=>{
    password=el('password').value;
    el('password').value='';
    const proof=await getSrp(info,{username:el('address').value.trim(),password});
    expected=proof.expectedServerProof;
    return send('proof',{client:proof.clientEphemeral,proof:proof.clientProof});
});
run('resume',()=>send('verify'));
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
    if (setupLink && permissions.agent) permissions.setup_link=true;
    if (setupMail && (permissions.iphone || permissions.agent)) permissions.email_setup=true;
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
        await advance({step:'expired'});
    },2500);
}
run('approve',()=>enabled('agent') && !setupLink?send('offer'):approve());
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
    if (!enabled('agent') && !enabled('iphone') && !enabled('android') ||
        !el('picker').hidden && !el('calendars').querySelector(':checked')) {
        event.preventDefault();
        event.stopImmediatePropagation();
        notice('Choose at least one service and select calendars if enabled.');
    }
},true);
run('cancel',async()=>{ try {await send('cancel');} finally {close();} });
el('erase').onclick=close;
if (link && isSecureContext && crypto.subtle) {
    Api.init({});
    CryptoProxy.setEndpoint(new Api());
    el('intro').hidden=true;
    el('begin').hidden=false;
}
