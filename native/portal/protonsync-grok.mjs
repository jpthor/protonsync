// SPDX-License-Identifier: GPL-3.0-only
// A single-account stdio client for the member's own bot host. Node 20+.
// No dependency installation. No bearer in process arguments, output or MCP config.
import {createHash, randomBytes} from 'node:crypto';
import {mkdirSync, lstatSync, readFileSync, writeFileSync, linkSync, unlinkSync} from 'node:fs';
import {homedir} from 'node:os';
import {join} from 'node:path';
import {createInterface} from 'node:readline';

process.umask(0o077);
const dir=join(homedir(),'.protonsync-grok');
const file=join(dir,'connection.json');
const hash=s=>createHash('sha256').update(s).digest('hex');
const fail=()=>{throw Error()};
function privatePath(path,directory) {
    const st=lstatSync(path);
    if (st.uid!==process.getuid() || st.mode&0o077 || !(directory?st.isDirectory():st.isFile())) fail();
}
function validate({auth,mcp,label,key}) {
    for (const host of [auth,mcp]) {
        if (typeof host!=='string' || host.length>253 || !/^[a-z0-9.-]+$/.test(host) ||
            !host.includes('.') || new URL('https://'+host).hostname!==host) fail();
    }
    if (auth===mcp || !/^family-[a-f0-9]{16}$/.test(label) || !/^vm1_[0-9a-f]{64}$/.test(key)) fail();
}
function load() {
    privatePath(dir,true);
    privatePath(file,false);
    const state=JSON.parse(readFileSync(file,'utf8'));
    validate(state);
    return state;
}
async function post(url,body,headers) {
    return fetch(url,{method:'POST',body,headers:{'content-type':'application/json',...headers},
        redirect:'error',signal:AbortSignal.timeout(235000)});
}
async function pair(auth,mcp) {
    let raw='';
    for await(const chunk of process.stdin) {
        raw+=chunk;
        if(raw.length>512) fail();
    }
    const prefix='https://'+auth+'/connect.txt#';
    if (!raw.trim().startsWith(prefix)) fail();
    const parts=/^(family-[0-9a-f]{16})\.([0-9a-f]{64})$/.exec(raw.trim().slice(prefix.length));
    if (!parts) fail();
    const [,label,link]=parts;
    const state={auth,mcp,label,key:'vm1_'+randomBytes(32).toString('hex')};
    validate(state);
    mkdirSync(dir,{recursive:true,mode:0o700});
    privatePath(dir,true);
    try {
        const old=load();
        if (old.auth!==auth || old.mcp!==mcp || old.label!==label) fail();
        state.key=old.key;
    } catch (e) {
        if (e.code!=='ENOENT') fail();
        const tmp=file+'.'+randomBytes(12).toString('hex');
        writeFileSync(tmp,JSON.stringify(state),{flag:'wx',mode:0o600});
        try {linkSync(tmp,file)} finally {unlinkSync(tmp)}
    }
    const digest=hash(['protonsync-agent-v1',label,auth,mcp,state.key].join('|'));
    const response=await post('https://'+auth+'/join/'+label,JSON.stringify({action:'pair',digest,link}),
        {origin:'https://'+auth});
    if (response.status!==200) fail();
    const reply=await response.json();
    if (reply.step!=='pair' || !Number.isSafeInteger(reply.expires)) fail();
    console.log(reply.active===true?'Paired. Run the connection check.':'Ready. Tap Connect Grok on the original ProtonSync page.');
}
async function rpc(state,body) {
    const r=await post('https://'+state.mcp+'/mcp/'+state.label,body,{authorization:'Bearer '+state.key});
    if (r.status===202) return;
    if (r.status!==200) fail();
    const result=await r.json();
    if (result.jsonrpc!=='2.0' || JSON.stringify(result).includes(state.key)) fail();
    return result;
}
async function main([mode,...args]) {
    if (!process.getuid?.() || process.env.NODE_TLS_REJECT_UNAUTHORIZED==='0') fail();
    if (mode==='pair' && args.length===2) return pair(...args);
    const state=load();
    if (mode==='check') {
        const init=await rpc(state,JSON.stringify({jsonrpc:'2.0',id:1,method:'initialize',
            params:{protocolVersion:'2025-06-18',capabilities:{},clientInfo:{name:'protonsync-grok',version:'1'}}}));
        if (!init?.result?.serverInfo) fail();
        console.log('ProtonSync connected.');
        return;
    }
    if (mode!=='stdio' || args.length) fail();
    const lines=createInterface({input:process.stdin,crlfDelay:Infinity});
    for await (const line of lines) {
        if (!line.trim()) continue;
        if (Buffer.byteLength(line)>8388608) fail();
        const result=await rpc(state,line);
        if (result) console.log(JSON.stringify(result));
    }
}
main(process.argv.slice(2)).catch(()=>{
    console.error('ProtonSync connection unavailable. Check the host, private account and pairing step. Keep any existing connection file.');
    process.exitCode=1;
});
